package main

import (
	"embed"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"time"
)

//go:embed static
var staticFiles embed.FS

func main() {
	listenAddr := flag.String("listen", "100.94.117.15:8080", "address to listen on")
	confPath := flag.String("config", "/etc/wireguard/wg0.conf", "path to wg0.conf")
	cacheTTL := flag.Duration("cache-ttl", 1*time.Hour, "relay list cache TTL")
	containerMode := flag.Bool("container", false, "run in container mode (use wg-quick directly instead of systemctl)")
	routingScript := flag.String("routing-script", "/app/routing.sh", "path to routing script (container mode)")
	flag.Parse()

	cache := NewRelayCache(*cacheTTL)
	handlers := NewHandlers(cache, *confPath, *containerMode, *routingScript)

	// Pre-warm the cache
	go func() {
		if _, err := cache.GetRelays(); err != nil {
			log.Printf("Warning: initial relay fetch failed: %v", err)
		}
	}()

	// Serve embedded static files
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))
	mux.HandleFunc("/api/status", handlers.HandleStatus)
	mux.HandleFunc("/api/relays", handlers.HandleRelays)
	mux.HandleFunc("/api/switch", handlers.HandleSwitch)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		data, err := staticFiles.ReadFile("static/index.html")
		if err != nil {
			http.Error(w, "internal error", 500)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	})

	log.Printf("Listening on %s", *listenAddr)
	if err := http.ListenAndServe(*listenAddr, mux); err != nil {
		log.Fatal(err)
	}
}
