// Package config loads Specter's JSON config: which hosts are APIs on the map,
// where arcs end, and the links and limits around them.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/linq-team/specter/internal/event"
)

// API is one routing rule; rules are tried in order and the first match wins.
type API struct {
	Name  string   `json:"name"`
	Label string   `json:"label"`
	Hosts []string `json:"hosts"` // case-insensitive exact, or "*" for any host
	// When set, the rule only matches paths starting with one of these.
	PathPrefixes []string `json:"pathPrefixes,omitempty"`
}

// Origin is where every arc ends: your servers.
type Origin struct {
	Lat   float64 `json:"lat"`
	Lon   float64 `json:"lon"`
	Label string  `json:"label"`
}

// View is a region button next to "World".
type View struct {
	Name   string        `json:"name"`
	Bounds [2][2]float64 `json:"bounds"` // [[west, south], [east, north]]
}

// Link is a labeled http(s) URL. Placeholders like {from} are filled in by the page.
type Link struct {
	Label string `json:"label"`
	URL   string `json:"url,omitempty"`
}

// Drilldown is a link (or, with only Text, a note) in the inspect card; APIs limits which selections show it.
type Drilldown struct {
	Link
	Text string   `json:"text,omitempty"`
	APIs []string `json:"apis,omitempty"`
}

// Config is the whole config file.
type Config struct {
	// Title names this deployment in the page title, heading and messages.
	Title string `json:"title"`
	APIs  []API  `json:"apis"`
	// Links sit in the panel: your dashboards, runbooks and the like.
	Links             []Link      `json:"links"`
	Origin            *Origin     `json:"origin"`
	Views             []View      `json:"views"`
	Drilldowns        []Drilldown `json:"drilldowns"`
	IdentityHeader    string      `json:"identityHeader"`
	TrustForwardedFor bool        `json:"trustForwardedFor"`
	MaxViewers        int         `json:"maxViewers"`
	PerViewer         int         `json:"perViewer"`
}

// Demo is used when there is no config file: every host is one API.
func Demo() *Config {
	c := &Config{APIs: []API{{Name: "web", Label: "Web", Hosts: []string{"*"}}}, Origin: &Origin{Lat: 38.9, Lon: -77.4, Label: "origin"}}
	c.defaults()
	return c
}

// Load reads path; a missing file is the demo config, anything invalid is an error.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		slog.Warn("no config file, using the demo config", "path", path)
		return Demo(), nil
	}
	if err != nil {
		return nil, err
	}
	c, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c, nil
}

// Parse decodes and validates a config. Unknown fields are errors, so typos fail loudly.
func Parse(b []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) { // More is false before a stray } or ]
		return nil, errors.New("trailing data after the JSON object")
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	c.defaults()
	return &c, nil
}

var validName = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

func (c *Config) validate() error {
	if len(c.APIs) == 0 {
		return errors.New("apis: at least one rule is required")
	}
	for i, a := range c.APIs {
		if !validName.MatchString(a.Name) {
			return fmt.Errorf("apis[%d]: name %q must match [a-z0-9-]{1,32}", i, a.Name)
		}
		if len(a.Hosts) == 0 || slices.Contains(a.Hosts, "") {
			return fmt.Errorf("apis[%d] (%s): hosts must be non-empty", i, a.Name)
		}
		for _, p := range a.PathPrefixes {
			if !strings.HasPrefix(p, "/") {
				return fmt.Errorf("apis[%d] (%s): pathPrefix %q must start with /", i, a.Name, p)
			}
		}
	}
	if c.Origin == nil {
		return errors.New("origin is required")
	}
	if !event.ValidLatLon(c.Origin.Lat, c.Origin.Lon) {
		return fmt.Errorf("origin: lat %v lon %v out of range", c.Origin.Lat, c.Origin.Lon)
	}
	for i, v := range c.Views {
		sw, ne := v.Bounds[0], v.Bounds[1]
		if v.Name == "" || !event.ValidLatLon(sw[1], sw[0]) || !event.ValidLatLon(ne[1], ne[0]) || sw[1] >= ne[1] {
			return fmt.Errorf("views[%d]: needs a name and bounds [[west,south],[east,north]] with south < north", i)
		}
	}
	for i, l := range c.Links {
		if l.Label == "" || !httpURL(l.URL) {
			return fmt.Errorf("links[%d]: needs a label and an http(s) url, got url %q", i, l.URL)
		}
	}
	for i, d := range c.Drilldowns {
		if d.Label == "" || (d.URL == "" && d.Text == "") || d.URL != "" && !httpURL(d.URL) {
			return fmt.Errorf("drilldowns[%d]: needs a label and an http(s) url or text, got url %q", i, d.URL)
		}
		for _, n := range d.APIs {
			if !slices.ContainsFunc(c.APIs, func(a API) bool { return a.Name == n }) {
				return fmt.Errorf("drilldowns[%d]: unknown api %q", i, n)
			}
		}
	}
	if c.MaxViewers < 0 || c.PerViewer < 0 {
		return errors.New("maxViewers and perViewer must not be negative")
	}
	return nil
}

// httpURL keeps javascript: and friends out of links that the page renders.
func httpURL(u string) bool {
	u = strings.ToLower(u)
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

func (c *Config) defaults() {
	if c.Title == "" {
		c.Title = "Specter"
	}
	for i := range c.APIs {
		a := &c.APIs[i]
		if a.Label == "" {
			a.Label = a.Name
		}
		for j, h := range a.Hosts {
			a.Hosts[j] = strings.ToLower(h)
		}
	}
	if c.MaxViewers == 0 {
		c.MaxViewers = 200
	}
	if c.PerViewer == 0 {
		c.PerViewer = 5
	}
}

// API names the API a request belongs to, or "" when no rule matches.
func (c *Config) API(host, path string) string {
	host = strings.ToLower(host)
	if host == "" { // e.g. Logpush's destination validation POST, even under a "*" rule
		return ""
	}
	for _, a := range c.APIs {
		if !slices.Contains(a.Hosts, host) && !slices.Contains(a.Hosts, "*") {
			continue
		}
		if len(a.PathPrefixes) == 0 || slices.ContainsFunc(a.PathPrefixes, func(p string) bool { return strings.HasPrefix(path, p) }) {
			return a.Name
		}
	}
	return ""
}

// Names lists each API name once, in rule order; several rules may share a name.
func (c *Config) Names() []string {
	var out []string
	for _, a := range c.APIs {
		if !slices.Contains(out, a.Name) {
			out = append(out, a.Name)
		}
	}
	return out
}

// Hosts is every configured host, or nil (no filter) when any rule uses "*".
func (c *Config) Hosts() []string {
	var out []string
	for _, a := range c.APIs {
		for _, h := range a.Hosts {
			if h == "*" {
				return nil
			}
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// Public is the browser's view of the config, without identity or limit settings.
// version is the build, so the page can show it.
func (c *Config) Public(version string) []byte {
	type api struct {
		Name  string `json:"name"`
		Label string `json:"label"`
		Host  string `json:"host,omitempty"` // first exact host, for the {host} drill-down placeholder
	}
	apis := []api{}
	seen := map[string]bool{}
	for _, a := range c.APIs { // the first rule with a name speaks for it
		if seen[a.Name] {
			continue
		}
		seen[a.Name] = true
		host := ""
		if i := slices.IndexFunc(a.Hosts, func(h string) bool { return h != "*" }); i >= 0 {
			host = a.Hosts[i]
		}
		apis = append(apis, api{a.Name, a.Label, host})
	}
	b, _ := json.Marshal(struct {
		Title      string      `json:"title"`
		Version    string      `json:"version"`
		APIs       []api       `json:"apis"`
		Links      []Link      `json:"links"`
		Origin     *Origin     `json:"origin"`
		Views      []View      `json:"views"`
		Drilldowns []Drilldown `json:"drilldowns"`
	}{c.Title, version, apis, orEmpty(c.Links), c.Origin, orEmpty(c.Views), orEmpty(c.Drilldowns)})
	return b // plain structs with validated, finite floats always marshal
}

// orEmpty makes a nil slice marshal as [], which the page can iterate.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
