package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// Service mirrors the frontend service object.
type Service struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	URL         string `json:"url"`
	Category    string `json:"category"`
	Description string `json:"description"`
}

var db *sql.DB
var staticDir string
var seedFile string

func main() {
	dbPath := envOr("DB_PATH", "data/services.db")
	addr := envOr("ADDR", ":8080")
	staticDir = envOr("STATIC_DIR", "static")
	seedFile = envOr("SEED_FILE", "seed.json")

	var err error
	db, err = openDB(dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()

	if err := initDB(); err != nil {
		log.Fatalf("init db: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/services", listServices)
	mux.HandleFunc("GET /api/defaults", getDefaults)
	mux.HandleFunc("POST /api/services", createService)
	mux.HandleFunc("PUT /api/services", replaceServices)
	mux.HandleFunc("PUT /api/services/{id}", updateService)
	mux.HandleFunc("DELETE /api/services/{id}", deleteService)
	mux.Handle("/", http.FileServer(http.Dir(staticDir)))

	log.Printf("selfhost-ui listening on %s (db: %s, static: %s)", addr, dbPath, staticDir)
	log.Fatal(http.ListenAndServe(addr, mux))
}

// ---------- db ----------

func openDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return nil, err
	}
	// SQLite allows a single writer; one connection avoids "database is locked".
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA busy_timeout=5000"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

func initDB() error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS services (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		url         TEXT NOT NULL,
		category    TEXT NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return err
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM services`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		seed := loadSeed()
		if len(seed) == 0 {
			log.Printf("empty db — no seed file at %s, starting fresh", seedFile)
			return nil
		}
		log.Printf("empty db — seeding %d services from %s", len(seed), seedFile)
		return replaceAll(seed)
	}
	return nil
}

func replaceAll(list []Service) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM services`); err != nil {
		return err
	}
	for _, s := range list {
		if s.ID == "" {
			s.ID = newID()
		}
		if _, err := tx.Exec(`INSERT INTO services (id, name, url, category, description) VALUES (?, ?, ?, ?, ?)`,
			s.ID, s.Name, s.URL, s.Category, s.Description); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ---------- api handlers ----------

func listServices(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`SELECT id, name, url, category, description FROM services ORDER BY rowid`)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	list := []Service{}
	for rows.Next() {
		var s Service
		if err := rows.Scan(&s.ID, &s.Name, &s.URL, &s.Category, &s.Description); err != nil {
			httpError(w, http.StatusInternalServerError, err.Error())
			return
		}
		list = append(list, s)
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": list})
}

// getDefaults returns the seed file contents — the frontend's "reset" restores it.
func getDefaults(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"services": loadSeed()})
}

func createService(w http.ResponseWriter, r *http.Request) {
	var s Service
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s = normalizeSvc(s)
	if s.Name == "" || s.URL == "" {
		httpError(w, http.StatusBadRequest, "name and url are required")
		return
	}
	if s.ID == "" {
		s.ID = newID()
	}
	if _, err := db.Exec(`INSERT INTO services (id, name, url, category, description) VALUES (?, ?, ?, ?, ?)`,
		s.ID, s.Name, s.URL, s.Category, s.Description); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"service": s})
}

func updateService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var s Service
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	s = normalizeSvc(s)
	if s.Name == "" || s.URL == "" {
		httpError(w, http.StatusBadRequest, "name and url are required")
		return
	}
	res, err := db.Exec(`UPDATE services SET name = ?, url = ?, category = ?, description = ? WHERE id = ?`,
		s.Name, s.URL, s.Category, s.Description, id)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpError(w, http.StatusNotFound, "service not found")
		return
	}
	s.ID = id
	writeJSON(w, http.StatusOK, map[string]any{"service": s})
}

func deleteService(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	res, err := db.Exec(`DELETE FROM services WHERE id = ?`, id)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpError(w, http.StatusNotFound, "service not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// replaceServices replaces the whole list — used by import and reset.
func replaceServices(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Services []Service `json:"services"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	seen := map[string]bool{}
	list := make([]Service, 0, len(body.Services))
	for _, s := range body.Services {
		s = normalizeSvc(s)
		if s.ID == "" || seen[s.ID] {
			s.ID = newID()
		}
		seen[s.ID] = true
		list = append(list, s)
	}
	if err := replaceAll(list); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": list})
}

// ---------- helpers ----------

// loadSeed reads the optional seed file (SEED_FILE, default seed.json). It lets
// users keep their service list out of the repo: drop a UI export into seed.json
// and any fresh DB will be seeded from it. Missing/invalid file = start empty.
func loadSeed() []Service {
	data, err := os.ReadFile(seedFile)
	if err != nil {
		return []Service{}
	}
	var list []Service
	if err := json.Unmarshal(data, &list); err != nil {
		log.Printf("warning: ignoring seed file %s: %v", seedFile, err)
		return []Service{}
	}
	out := make([]Service, 0, len(list))
	for _, s := range list {
		s = normalizeSvc(s)
		if s.Name == "" || s.URL == "" {
			continue
		}
		out = append(out, s)
	}
	return out
}

func normalizeSvc(s Service) Service {
	s.ID = strings.TrimSpace(s.ID)
	s.Name = strings.TrimSpace(s.Name)
	s.URL = strings.TrimSpace(s.URL)
	s.Category = strings.TrimSpace(s.Category)
	s.Description = strings.TrimSpace(s.Description)
	lower := strings.ToLower(s.URL)
	if s.URL != "" && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		s.URL = "http://" + s.URL
	}
	return s
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "s" + hex.EncodeToString(b)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
