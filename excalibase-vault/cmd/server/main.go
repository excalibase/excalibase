package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/excalibase/excalibase-vault/internal/handler"
	"github.com/excalibase/provisioning-poc/pkg/kmsseal"
	"github.com/excalibase/provisioning-poc/pkg/pgonce"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func main() {
	port := envOr("PORT", "24010")
	dbURL, err := vaultDBURL()
	if err != nil {
		log.Fatal(err)
	}
	corsOrigins := envOr("CORS_ORIGINS", "*")
	accessTokens := parseTokens(os.Getenv("VAULT_ACCESS_TOKENS"))

	db, err := openStore(dbURL)
	if err != nil {
		log.Fatalf("Failed to connect Postgres: %v", err)
	}
	defer db.Close()

	v, err := vault.NewWithStore(vault.NewPostgresStore(db))
	if err != nil {
		log.Fatalf("Failed to init vault (postgres): %v", err)
	}
	defer v.Close()
	log.Println("Using PostgreSQL vault store")

	if err := unsealAtBoot(v); err != nil {
		log.Fatalf("vault unseal: %v", err)
	}

	// Auto-unseal
	if unsealKey := os.Getenv("VAULT_UNSEAL_KEY"); unsealKey != "" && v.Initialized() && v.Sealed() {
		progress, err := v.Unseal(unsealKey)
		if err != nil {
			log.Printf("WARN: auto-unseal failed: %v", err)
		} else if progress.Done {
			log.Println("Vault auto-unsealed")
		}
	}

	h := handler.NewVaultHandler(v)
	r := chi.NewRouter()
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(corsMiddleware(corsOrigins))

	h.Routes(r, accessTokens)

	addr := fmt.Sprintf(":%s", port)
	log.Printf("Excalibase vault starting on %s", addr)
	if err := newServer(addr, r).ListenAndServe(); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}

// newServer bounds the size and the time of request headers, which are read
// before anybody is identified (EXC-1449); as the platform server's httplimit.
func newServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 64 << 10}
}

func corsMiddleware(origins string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", origins)
			w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// vaultDBURL is the Postgres connection the vault stores its barrier and
// secrets in. There is no file-backed fallback: the vault is Postgres-only.
func vaultDBURL() (string, error) {
	url := strings.TrimSpace(os.Getenv("VAULT_DB_URL"))
	if url == "" {
		return "", errors.New("VAULT_DB_URL is required (Postgres connection string for the vault store)")
	}
	return url, nil
}

// unsealAtBoot opens the vault from a KMS-wrapped unseal key when one is
// configured, and refuses to start rather than run sealed when it cannot.
// Mixing it with a plaintext VAULT_UNSEAL_KEY is refused: no fallback.
func unsealAtBoot(v *vault.Vault) error {
	ciphertext := os.Getenv("VAULT_UNSEAL_KEY_CIPHERTEXT")
	if ciphertext == "" {
		return nil
	}
	if os.Getenv("VAULT_UNSEAL_KEY") != "" {
		return errors.New("set either VAULT_UNSEAL_KEY_CIPHERTEXT or VAULT_UNSEAL_KEY, not both")
	}
	client, err := kmsseal.NewClient(context.Background())
	if err != nil {
		return err
	}
	return kmsseal.UnsealAtBoot(context.Background(), v, client, ciphertext)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func parseTokens(raw string) []string {
	if raw == "" {
		return nil
	}
	var tokens []string
	for _, t := range strings.Split(raw, ",") {
		t = strings.TrimSpace(t)
		if t != "" {
			tokens = append(tokens, t)
		}
	}
	return tokens
}

// openStore opens the vault's own database: a write whose answer is lost is told, a read is asked again.
func openStore(dbURL string) (*sql.DB, error) {
	connector, err := pgonce.NewConnector(dbURL, &net.Dialer{}, pgonce.ReadsAgain)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(connector), nil
}
