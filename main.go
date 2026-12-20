package main

import (
	"crypto/subtle"
	"embed"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"
)

//go:embed static
var staticFiles embed.FS

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:8080", "address to listen on")
	confPath := flag.String("config", "/etc/wireguard/wg0.conf", "path to wg0.conf")
	cacheTTL := flag.Duration("cache-ttl", 1*time.Hour, "relay list cache TTL")
	containerMode := flag.Bool("container", false, "run in container mode (use wg-quick directly instead of systemctl)")
	routingScript := flag.String("routing-script", "/app/routing.sh", "path to routing script (container mode)")
	flag.Parse()
	auth, err := loadAuth(os.Getenv("MULLGATE_PROXY_IP"), os.Getenv("MULLGATE_PASSWORD_FILE"))
	if err != nil {
		log.Fatal(err)
	}

	cache := NewRelayCache(*cacheTTL)
	handlers := NewHandlers(cache, *confPath, *containerMode, *routingScript)
	go handlers.Monitor()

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
	server := http.Server{Addr: *listenAddr, Handler: auth.protect(mux), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	log.Fatal(server.ListenAndServe())
}

type access struct {
	proxy    netip.Addr
	password string
}

func loadAuth(proxy, file string) (access, error) {
	if proxy != "" && file == "" {
		ip, err := netip.ParseAddr(proxy)
		if err == nil && !ip.IsUnspecified() {
			return access{proxy: ip.Unmap()}, nil
		}
	} else if proxy == "" && file != "" {
		data, err := os.ReadFile(file)
		password := strings.TrimSpace(string(data))
		if err == nil && len(password) >= 16 {
			return access{password: password}, nil
		}
	}
	return access{}, errors.New("set exactly one of MULLGATE_PROXY_IP or MULLGATE_PASSWORD_FILE (minimum 16 characters)")
}

func (a access) protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if a.proxy.IsValid() {
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			if err != nil || peer.Addr().Unmap() != a.proxy || strings.TrimSpace(r.Header.Get("X-Authentik-Username")) == "" {
				http.Error(w, "Forbidden", 403)
				return
			}
		} else if user, pass, ok := r.BasicAuth(); !ok || user != "admin" || a.password == "" || subtle.ConstantTimeCompare([]byte(pass), []byte(a.password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Mullgate"`)
			http.Error(w, "Authentication required", 401)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Method != http.MethodPost || r.URL.Path != "/api/switch" || r.Header.Get("X-Mullgate") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				http.Error(w, "Forbidden", 403)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 2048)
		}
		next.ServeHTTP(w, r)
	})
}
