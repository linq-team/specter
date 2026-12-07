package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const good = `{
	"apis": [
		{"name": "partner", "label": "Partner API", "hosts": ["API.example.com"], "pathPrefixes": ["/v3/", "/v1/orders/"]},
		{"name": "api", "label": "API", "hosts": ["api.example.com", "www.example.com"]},
		{"name": "partner", "hosts": ["partner.example.com"]}
	],
	"origin": {"lat": 38.9, "lon": -77.4, "label": "us-east-1"},
	"views": [{"name": "US", "bounds": [[-128, 23], [-65, 50]]}],
	"links": [{"label": "Runbook", "url": "https://wiki.example.com/runbook"}],
	"drilldowns": [{"label": "Cloudflare logs", "url": "https://dash.cloudflare.com/?host={host}"}],
	"identityHeader": "Cf-Access-Authenticated-User-Email",
	"trustForwardedFor": true,
	"perViewer": 3
}`

func TestParseGood(t *testing.T) {
	t.Parallel()
	c, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Specter" || c.MaxViewers != 200 || c.PerViewer != 3 || !c.TrustForwardedFor || c.APIs[2].Label != "partner" || c.Origin.Label != "us-east-1" {
		t.Fatalf("%+v", c)
	}
	if n := c.Names(); !slices.Equal(n, []string{"partner", "api"}) {
		t.Fatalf("names %v", n)
	}
	if h := c.Hosts(); !slices.Equal(h, []string{"api.example.com", "www.example.com", "partner.example.com"}) {
		t.Fatalf("hosts %v", h)
	}
}

func TestDrilldownTextAndAPIFilter(t *testing.T) {
	t.Parallel()
	js := `{"apis": [{"name": "web", "hosts": ["*"]}], "origin": {"lat": 1, "lon": 2},
		"drilldowns": [{"label": "Logs live elsewhere", "text": "see the vendor console", "apis": ["web"]}]}`
	if _, err := Parse([]byte(js)); err != nil {
		t.Fatal(err)
	}
}

func TestParseBad(t *testing.T) {
	t.Parallel()
	origin := `"origin": {"lat": 1, "lon": 2}`
	api := `"apis": [{"name": "web", "hosts": ["*"]}]`
	for name, js := range map[string]string{
		"no apis":         `{"apis": [], ` + origin + `}`,
		"bad name":        `{"apis": [{"name": "Partner API", "hosts": ["a"]}], ` + origin + `}`,
		"long name":       `{"apis": [{"name": "` + strings.Repeat("a", 33) + `", "hosts": ["a"]}], ` + origin + `}`,
		"no hosts":        `{"apis": [{"name": "a"}], ` + origin + `}`,
		"empty host":      `{"apis": [{"name": "a", "hosts": [""]}], ` + origin + `}`,
		"relative prefix": `{"apis": [{"name": "a", "hosts": ["a"], "pathPrefixes": ["v3/"]}], ` + origin + `}`,
		"missing origin":  `{` + api + `}`,
		"origin range":    `{` + api + `, "origin": {"lat": 91, "lon": 0}}`,
		"view bounds":     `{` + api + `, ` + origin + `, "views": [{"name": "x", "bounds": [[0, 50], [10, 20]]}]}`,
		"js drilldown":    `{` + api + `, ` + origin + `, "drilldowns": [{"label": "x", "url": "javascript:alert(1)"}]}`,
		"ftp drilldown":   `{` + api + `, ` + origin + `, "drilldowns": [{"label": "x", "url": "ftp://example.com/"}]}`,
		"js link":         `{` + api + `, ` + origin + `, "links": [{"label": "x", "url": "JavaScript:alert(1)"}]}`,
		"unlabeled link":  `{` + api + `, ` + origin + `, "links": [{"url": "https://example.com/"}]}`,
		"empty drilldown": `{` + api + `, ` + origin + `, "drilldowns": [{"label": "x"}]}`,
		"drilldown api":   `{` + api + `, ` + origin + `, "drilldowns": [{"label": "x", "text": "t", "apis": ["nope"]}]}`,
		"negative cap":    `{` + api + `, ` + origin + `, "perViewer": -1}`,
		"unknown field":   `{` + api + `, ` + origin + `, "maxviewer": 5}`,
		"trailing":        `{` + api + `, ` + origin + `} {}`,
		"trailing brace":  `{` + api + `, ` + origin + `}}`,
		"trailing ]":      `{` + api + `, ` + origin + `}]`,
		"trailing word":   `{` + api + `, ` + origin + `} x`,
		"not json":        `apis: []`,
	} {
		if _, err := Parse([]byte(js)); err == nil {
			t.Errorf("%s: accepted %s", name, js)
		}
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	c, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || !slices.Equal(c.Names(), []string{"web"}) || c.Hosts() != nil || c.API("anything.test", "/") != "web" || c.Origin == nil {
		t.Fatalf("demo: %+v %v", c, err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(p, []byte(`{"apis": []}`), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), p) {
		t.Fatalf("invalid file: %v", err)
	}
}

func TestAPIFirstMatchWins(t *testing.T) {
	t.Parallel()
	c, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[[2]string]string{
		{"api.example.com", "/v3/chats/1"}: "partner", {"API.example.com", "/v1/orders/7"}: "partner",
		{"api.example.com", "/api/v3/users/1"}: "api", {"api.example.com", "/v3"}: "api",
		{"www.example.com", "/v3/x"}: "api", {"partner.example.com", "/x"}: "partner", {"other.example", "/v3/x"}: "",
	} {
		if got := c.API(in[0], in[1]); got != want {
			t.Errorf("API(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
	// "*" catches the rest but not what an earlier rule took; it also turns off the host filter.
	c.APIs = append(c.APIs, API{Name: "other", Hosts: []string{"*"}})
	if c.API("other.example", "/") != "other" || c.API("api.example.com", "/v3/x") != "partner" || c.Hosts() != nil {
		t.Fatal("wildcard rule")
	}
}

func TestEmptyHostMatchesNoRule(t *testing.T) {
	t.Parallel()
	if got := Demo().API("", "/"); got != "" { // Logpush validation POST under the demo "*" rule
		t.Fatalf("got %q", got)
	}
}
