// The piano server: the library of recordings, the bookshelf of sheet music, the scores and their
// performances, and the queue of what is playing where (docs/server.md). Family SSO through trellis.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"trellis"

	"piano/internal/catalogue"
	"piano/internal/hub"
	"piano/internal/library"
	"piano/internal/pipeline"
	"piano/internal/scores"
	"piano/internal/shelf"
	"piano/internal/smf"
	"piano/internal/sources"
	"piano/internal/zeus"
)

//go:embed web
var webFiles embed.FS

func init() { trellis.ConfigureLogger() }

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func secretOr(k string, minLen int, consequence string) string {
	v := strings.TrimSpace(os.Getenv(k))
	if len(v) >= minLen {
		return v
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	log.Printf("%s unset or shorter than %d chars — using a random one; %s", k, minLen, consequence)
	return hex.EncodeToString(b)
}

// newServer puts the server together over a data directory (its own) and a library directory
// (the librarian's: library.json, people.json, midi-files/).
func newServer(ctx context.Context, dataDir, libraryDir string, z *zeus.Client) (*Server, error) {
	s := &Server{lib: library.Open(libraryDir), favs: &favourites{dir: filepath.Join(dataDir, "favourites")},
		zeusReady: z.Ready()}
	if err := s.lib.Reload(); err != nil {
		log.Printf("the library: %v", err)
	}
	s.scores = scores.New(dataDir, pipeline.New(z).Convert)
	s.scores.Fetch = func(url string) ([]byte, error) { return sources.Get(sources.SafeURL(url)) }
	s.scores.Canonical = catalogue.Canonical
	if from := os.Getenv("PIANO_TEST_SOURCES"); strings.HasPrefix(from, "http://127.0.0.1:") {
		s.scores.AlsoFrom = from // the browser tests' stand-in sources; never set in a deployment
	}
	s.scores.MidiDuration = func(midi []byte) (float64, error) {
		ev, _, err := smf.Load(midi)
		if err != nil {
			return 0, fmt.Errorf("that MIDI can't be played: %v", err)
		}
		d := 0.0
		for _, e := range ev {
			d = max(d, e.Time)
		}
		return d, nil
	}
	var err error
	if s.shelf, err = shelf.New(dataDir, sources.Plugins(), time.Now); err != nil {
		return nil, err
	}
	ps := &pieces{lib: s.lib, scores: s.scores}
	s.pieces = ps
	s.hub = hub.New(ps.Piece, time.Now)
	s.scores.OnChange = s.hub.Refresh // a score performed again: whoever has it loaded gets the new notes
	s.commands = s.transport()
	for name, c := range s.content() {
		s.commands[name] = c
	}
	s.ask = newAsking(dataDir, z, s.hub)
	for name, c := range s.companion() {
		s.commands[name] = c
	}
	go s.scores.Run(ctx)
	go s.shelf.Run(ctx)
	return s, nil
}

// static serves the web player (embedded), stamped with the build so a new one is not cached over,
// and the librarian's files beside it, as the page has always fetched them.
func (s *Server) static(libraryDir string) http.Handler {
	web, _ := fs.Sub(webFiles, "web")
	files := http.FileServer(http.FS(web))
	index, _ := fs.ReadFile(web, "index.html")
	index = []byte(strings.ReplaceAll(string(index), "__BUILD__", trellis.BuildCommitShort()))
	lib := http.FileServer(http.Dir(libraryDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/" || p == "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(index)
		case p == "/library.json" || p == "/people.json" || strings.HasPrefix(p, "/midi-files/"):
			w.Header().Set("Cache-Control", "no-cache")
			lib.ServeHTTP(w, r)
		default:
			files.ServeHTTP(w, r)
		}
	})
}

func handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "version": trellis.BuildCommitShort()})
}

func main() {
	dataDir := envOr("PIANO_DATA_DIR", "./data")
	libraryDir := envOr("PIANO_LIBRARY_DIR", "./library")
	port := envOr("PIANO_HTTP_PORT", "8080")
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--healthcheck":
			os.Exit(trellis.RunHealthcheckCLI("http://127.0.0.1:"+port, os.Stdout))
		case "--version":
			fmt.Println("piano", trellis.BuildCommitShort())
			return
		}
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatal(err)
	}

	regMode := trellis.RegistrationClosed
	if os.Getenv("PIANO_ALLOW_REGISTRATION") == "1" {
		regMode = trellis.RegistrationOpen
	}
	var initAdmin *trellis.InitialAdmin
	if u, p := os.Getenv("PIANO_ADMIN_USER"), os.Getenv("PIANO_ADMIN_PASSWORD"); u != "" && p != "" {
		initAdmin = &trellis.InitialAdmin{Username: u, Password: p}
	}
	// pianod (the grand, on the Pi) is not a person: it comes with a token, and is let at its own
	// stream, its reports and the pieces it is told to play, and nothing else (handleCommand, deviceOwner).
	deviceToken := strings.TrimSpace(os.Getenv("PIANO_DEVICE_TOKEN"))
	if len(deviceToken) < 24 {
		if deviceToken != "" {
			log.Printf("PIANO_DEVICE_TOKEN is shorter than 24 characters — ignored; the grand cannot connect")
		}
		deviceToken = ""
	}
	// Another app's token for handing over performances (Saxy's "Keep on the piano"): score_add only.
	handoffToken := strings.TrimSpace(os.Getenv("PIANO_HANDOFF_TOKEN"))
	if len(handoffToken) < 24 {
		handoffToken = ""
	}
	baseURL := envOr("PIANO_BASE_URL", "http://localhost:"+port)
	auth, err := trellis.New(trellis.Config{
		DBPath:           filepath.Join(dataDir, "users.db"),
		SessionSecret:    secretOr("PIANO_SESSION_SECRET", 32, "sessions will not survive a restart"),
		RegistrationMode: regMode,
		InitialAdmin:     initAdmin,
		CookieSecure:     os.Getenv("PIANO_AUTH_COOKIE_SECURE") == "1",
		BaseURL:          baseURL,
		APIPrefix:        "/api/",
		Theme: trellis.Theme{
			AppName: "The Piano", PrimaryColor: "#c9a24a", AccentColor: "#e2c172",
			BGColor: "#14110f", SurfaceColor: "#1d1916", TextColor: "#efe6d2",
			LogoHTML: "🎹", FaviconEmoji: "🎹",
		},
		PublicPaths: []string{"/api/health"},
		BearerAuth: func(r *http.Request) *trellis.User {
			got, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !found {
				return nil
			}
			same := func(want string) bool {
				return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
			}
			switch {
			case same(deviceToken):
				return &trellis.User{ID: deviceUser, Username: "the grand piano", Role: trellis.RoleStandardUser, Active: true}
			case same(handoffToken):
				return &trellis.User{ID: appUser, Username: "another app", Role: trellis.RoleStandardUser, Active: true}
			}
			return nil
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	defer auth.Close()

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	z := &zeus.Client{URL: strings.TrimRight(os.Getenv("ZEUS_URL"), "/"), Token: strings.TrimSpace(os.Getenv("ZEUS_TOKEN"))}
	if !z.Ready() {
		log.Printf("ZEUS_URL or ZEUS_TOKEN unset — scores cannot be read or performed")
	}
	srv, err := newServer(ctx, dataDir, libraryDir, z)
	if err != nil {
		log.Fatal(err)
	}

	r := chi.NewRouter()
	r.Use(middleware.RealIP, middleware.Recoverer)
	r.Get("/api/health", handleHealth)
	auth.MountRoutes(r)
	r.Group(func(r chi.Router) {
		r.Use(auth.Middleware())
		srv.routes(r) // (its first middleware keeps the tokens that are not people to their own paths)
		r.Handle("/*", srv.static(libraryDir))
	})

	hs := &http.Server{Addr: ":" + port, Handler: r, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("piano listening on :%s (data %s, library %s, base %s)", port, dataDir, libraryDir, baseURL)
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	stop()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(shut)
	srv.ask.history.Flush() // what is playing as the server stops is a listen too
}
