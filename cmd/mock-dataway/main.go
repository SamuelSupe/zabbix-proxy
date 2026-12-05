package main

import (
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GuanceCloud/cliutils/point"
)

func main() {
	addr := flag.String("listen", ":8080", "listen address")
	output := flag.String("output", "", "JSONL receipt file")
	drop := flag.Int64("drop-response-first", 0, "accept durably then close the first N responses")
	fail := flag.Int64("fail-first", 0, "return 503 for the first N requests")
	flag.Parse()
	var count, accepted atomic.Int64
	var mu sync.Mutex
	var writer io.Writer = os.Stdout
	var syncFile *os.File
	if *output != "" {
		f, e := os.OpenFile(*output, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if e != nil {
			log.Fatal(e)
		}
		defer f.Close()
		writer = f
		syncFile = f
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/v1/write/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		if r.URL.Path != "/v1/write/metric" && r.URL.Path != "/v1/write/keyevent" && r.URL.Path != "/v1/write/logging" && r.URL.Path != "/v1/write/object" {
			w.WriteHeader(404)
			return
		}
		if r.URL.Query().Get("token") == "" {
			w.WriteHeader(401)
			return
		}
		if count.Add(1) <= *fail {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(503)
			return
		}
		var reader io.Reader = io.LimitReader(r.Body, 64<<20)
		if r.Header.Get("Content-Encoding") == "gzip" {
			z, e := gzip.NewReader(reader)
			if e != nil {
				http.Error(w, "invalid gzip", 400)
				return
			}
			defer z.Close()
			reader = z
		}
		b, e := io.ReadAll(io.LimitReader(reader, (64<<20)+1))
		if len(b) > 64<<20 {
			w.WriteHeader(413)
			return
		}
		if e != nil {
			http.Error(w, "invalid request body", 400)
			return
		}
		dec := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
		defer point.PutDecoder(dec)
		pts, e := dec.Decode(b)
		if e != nil {
			http.Error(w, "invalid protobuf", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, p := range pts {
			record := map[string]any{"path": r.URL.Path, "point": p.LineProto(), "host": p.GetTag("host"), "item_key": p.GetTag("item_key"), "event_kind": p.GetTag("event_kind"), "received_at": time.Now().UTC(), "measurement": p.Name(), "service": p.GetTag("service")}
			if r.URL.Path == "/v1/write/metric" {
				fields := make(map[string]uint64)
				for key, value := range p.InfluxFields() {
					if number, ok := value.(uint64); ok {
						fields[key] = number
					}
				}
				if len(fields) > 0 {
					record["uint_fields"] = fields
				}
			}
			if e = json.NewEncoder(writer).Encode(record); e != nil {
				http.Error(w, "receipt storage failed", 503)
				return
			}
		}
		if syncFile != nil {
			if e = syncFile.Sync(); e != nil {
				http.Error(w, "receipt sync failed", 503)
				return
			}
		}
		if accepted.Add(1) <= *drop {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				http.Error(w, "cannot drop response", 500)
				return
			}
			conn.Close()
			return
		}
		w.WriteHeader(200)
	})
	server := http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	log.Fatal(server.ListenAndServe())
}
