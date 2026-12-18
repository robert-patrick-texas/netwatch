package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"netwatch/internal/auth"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

func TestTokenAuthAndRedaction(t *testing.T) {
	dir := t.TempDir()
	st, err := store.OpenSQLite(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := &auth.Auther{Store: st, RequireAuth: true}
	tok, secret, err := a.CreateToken(context.Background(), "op", domain.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" || tok.Hash != "" {
		t.Fatalf("secret once, hash not in return: %+v secret=%q", tok, secret)
	}

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role := auth.RoleFrom(r.Context())
		if !role.CanWrite() {
			t.Fatalf("role=%s", role)
		}
		w.WriteHeader(204)
	})
	h := a.Middleware(okHandler)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("want 401 got %d", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	req2.Header.Set("Authorization", "Bearer "+secret)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != 204 {
		t.Fatalf("want 204 got %d body=%s", rec2.Code, rec2.Body.String())
	}

	// Public path skips auth
	pub := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/public/status/x", nil)
	rec3 := httptest.NewRecorder()
	pub.ServeHTTP(rec3, req3)
	if rec3.Code != 200 {
		t.Fatalf("public %d", rec3.Code)
	}
}

func TestSecretRedaction(t *testing.T) {
	m := domain.RedactSecrets(map[string]string{"url": "http://x/secret", "token": "secret", "topic": "t", "header": "X-Api-Key:abc"})
	if m["token"] != "***" || m["url"] != "***" || m["header"] != "***" {
		t.Fatalf("%v", m)
	}
	if m["topic"] != "t" {
		t.Fatalf("topic should remain: %v", m)
	}
}
