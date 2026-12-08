// Command send-sample posts a fake Logpush batch to a local Specter.
// Usage: go run ./scripts/send-sample [url] [count]
// Set SPECTER_INGEST_TOKEN to send it as "Authorization: Bearer <token>".
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/linq-team/specter/web"
)

func main() {
	log.SetFlags(0)
	url, n := "http://localhost:8080/ingest", 200
	if len(os.Args) > 1 {
		url = os.Args[1]
	}
	if len(os.Args) > 2 {
		var err error
		if n, err = strconv.Atoi(os.Args[2]); err != nil || n < 1 {
			log.Fatalf("count %q: want a positive number", os.Args[2])
		}
	}
	hosts := []string{"api.example.com", "partner.example.com", "partner.example.com", "messages.example.com", "payments.example.com"}
	colos := []string{"ATL", "IAD", "LHR", "FRA", "GRU", "NRT", "SIN", "SYD", "JNB", "BOM"}
	// Mostly healthy, like a real API: 1 in 25 requests fails (401, 404 or 502) and 1 in 100 is blocked.
	actions := []string{"block", "managedChallenge"}
	statuses := []int{401, 404, 404, 502}
	// Raw paths with ids, phone numbers and queries; Specter must normalize them.
	paths := []string{"/v3/chats/12345/messages", "/v3/chats?limit=50", "/v1/customers/+15551234567/orders", "/v1/messages/3f2504e0-4f89-11d3-9a0c-0305e82c3301"}
	methods := []string{"GET", "GET", "POST", "PUT"}
	// Clients sit near real airports, so arcs start on land and go through the closest edge above.
	var places map[string][2]float64 // code -> [lon, lat]
	raw, _ := web.FS.ReadFile("colos.json")
	if err := json.Unmarshal(raw, &places); err != nil {
		log.Fatal(err)
	}
	airports := make([][2]float64, 0, len(places))
	for _, p := range places {
		airports = append(airports, p)
	}
	nearest := func(lon, lat float64) string { // shortcut: flat degrees, fine for picking an edge in a demo
		best, bestD := colos[0], math.Inf(1)
		for _, c := range colos {
			p := places[c]
			if d := (p[0]-lon)*(p[0]-lon) + (p[1]-lat)*(p[1]-lat); d < bestD {
				best, bestD = c, d
			}
		}
		return best
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	enc := json.NewEncoder(zw)
	for i := range n {
		status, action := 200, ""
		if rand.IntN(25) == 0 {
			status = statuses[rand.IntN(len(statuses))]
		}
		origin := status
		if status == 502 && rand.IntN(2) == 0 {
			origin = 0 // Cloudflare got nothing from origin: edge_error
		}
		if rand.IntN(100) == 0 {
			action = actions[rand.IntN(len(actions))]
		}
		a := airports[rand.IntN(len(airports))]
		lon, lat := a[0]+rand.Float64()-0.5, a[1]+rand.Float64()-0.5
		host, path, asn, colo := hosts[rand.IntN(len(hosts))], paths[rand.IntN(len(paths))], 16509, nearest(lon, lat)
		// A hot route: Denver via DEN to the Partner API (/v3/ paths), two thirds 500s. 1 in 20 records, so any
		// batch of 400 or more (the e2e seed, make sample, docker compose) has the 20 a route needs to be hot.
		if i%20 == 0 {
			host, path, lat, lon, asn, colo, status, origin, action = "api.example.com", paths[rand.IntN(2)], 39.7, -104.9, 7922, "DEN", 500, 500, ""
			if i%3 == 0 {
				status, origin = 200, 200
			}
		}
		_ = enc.Encode(map[string]any{ // into a bytes.Buffer: cannot fail
			"ClientRequestHost":    host,
			"ClientLatitude":       fmt.Sprint(lat),
			"ClientLongitude":      fmt.Sprint(lon),
			"ClientASN":            asn,
			"EdgeColoCode":         colo,
			"ClientRequestMethod":  methods[rand.IntN(len(methods))],
			"ClientRequestPath":    path,
			"EdgeResponseStatus":   status,
			"OriginResponseStatus": origin,
			"SecurityAction":       action,
			"SecurityActions":      []string{action},
			"EdgeStartTimestamp":   time.Now().Add(-time.Duration(rand.IntN(5000)) * time.Millisecond).UnixNano(),
		})
	}
	_ = zw.Close()
	req, err := http.NewRequest(http.MethodPost, url, &buf)
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-ndjson")
	if token := os.Getenv("SPECTER_INGEST_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		log.Fatalf("%s: %s", resp.Status, body)
	}
	fmt.Println(resp.Status)
}
