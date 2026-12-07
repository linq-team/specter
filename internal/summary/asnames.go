package summary

import (
	"bufio"
	"bytes"
	"compress/gzip"
	_ "embed"
	"strconv"
	"strings"
	"sync"
)

// asnames.csv.gz is "asn,name" lines from ipverse/asn-info (CC0-1.0); regenerate
// with scripts/gen-asnames.py.
//
//go:embed asnames.csv.gz
var asnamesGz []byte

// names is decoded on first use (~125k entries).
var names = sync.OnceValue(func() map[int64]string {
	m := map[int64]string{}
	zr, err := gzip.NewReader(bytes.NewReader(asnamesGz))
	if err != nil {
		panic(err) // embedded at build time; TestASNName catches a bad file
	}
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		a, n, _ := strings.Cut(sc.Text(), ",")
		if asn, err := strconv.ParseInt(a, 10, 64); err == nil {
			m[asn] = n
		}
	}
	return m
})

// ASNName is the AS handle (e.g. CLOUDFLARENET), "" when unknown.
func ASNName(asn int64) string { return names()[asn] }
