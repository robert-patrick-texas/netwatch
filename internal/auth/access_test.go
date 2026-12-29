package auth_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"netwatch/internal/auth"
	"netwatch/internal/domain"
	"netwatch/internal/store"
)

func newAuther(t *testing.T, requireAuth bool) (*auth.Auther, *store.SQLite) {
	t.Helper()
	st, err := store.OpenSQLite(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &auth.Auther{Store: st, RequireAuth: requireAuth}, st
}

// probe runs one request through the middleware and returns the status and
// the role the handler saw.
func probe(a *auth.Auther, req *http.Request) (int, domain.Role) {
	var seen domain.Role
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = auth.RoleFrom(r.Context())
		w.WriteHeader(204)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, seen
}

func loopbackReq(path string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "127.0.0.1:40000"
	r.Host = "127.0.0.1:19850"
	return r
}

func TestLoopbackBootstrapUntilFirstToken(t *testing.T) {
	a, st := newAuther(t, false)
	ctx := context.Background()
	if code, role := probe(a, loopbackReq("/api/v1/status")); code != 204 || role != domain.RoleAdmin {
		t.Fatalf("bootstrap: code=%d role=%q", code, role)
	}
	tok, secret, err := a.CreateToken(ctx, "first", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := probe(a, loopbackReq("/api/v1/status")); code != 401 {
		t.Fatalf("after first token, loopback without token: want 401, got %d", code)
	}
	r := loopbackReq("/api/v1/status")
	r.Header.Set("Authorization", "Bearer "+secret)
	if code, role := probe(a, r); code != 204 || role != domain.RoleViewer {
		t.Fatalf("token: code=%d role=%q", code, role)
	}
	if err := st.RevokeToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if code, role := probe(a, loopbackReq("/api/v1/status")); code != 204 || role != domain.RoleAdmin {
		t.Fatalf("all tokens revoked: bootstrap again, got code=%d role=%q", code, role)
	}
}

// TestStoreFailureIsNotARefusal checks that a request gets a 500, not a 401, when
// the tokens cannot be read. The socket peer needs no token, so it still gets in.
func TestStoreFailureIsNotARefusal(t *testing.T) {
	a, st := newAuther(t, false)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if code, role := probe(a, loopbackReq("/api/v1/status")); code != 500 || role != "" {
		t.Errorf("loopback: code=%d role=%q", code, role)
	}
	r := loopbackReq("/api/v1/status")
	r.Header.Set("Authorization", "Bearer nw_x")
	if code, role := probe(a, r); code != 500 || role != "" {
		t.Errorf("token: code=%d role=%q", code, role)
	}
	if code, role := probe(a, r.WithContext(auth.WithPeerCred(r.Context()))); code != 204 || role != domain.RoleAdmin {
		t.Errorf("socket peer: code=%d role=%q", code, role)
	}
}

func TestBootstrapRefusals(t *testing.T) {
	cases := []struct {
		name string
		mod  func(r *http.Request)
		req  bool
	}{
		{name: "remote peer", mod: func(r *http.Request) { r.RemoteAddr = "192.0.2.10:40000" }},
		{name: "require-auth", req: true},
		{name: "x-forwarded-for from a local proxy", mod: func(r *http.Request) { r.Header.Set("X-Forwarded-For", "203.0.113.7") }},
		{name: "forwarded from a local proxy", mod: func(r *http.Request) { r.Header.Set("Forwarded", "for=203.0.113.7") }},
		{name: "x-real-ip from a local proxy", mod: func(r *http.Request) { r.Header.Set("X-Real-IP", "203.0.113.7") }},
		{name: "dns rebinding host", mod: func(r *http.Request) { r.Host = "rebind.example.com:19850" }},
		{name: "unix socket peer of another user", mod: func(r *http.Request) { r.RemoteAddr = "@" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a, _ := newAuther(t, c.req)
			r := loopbackReq("/api/v1/status")
			if c.mod != nil {
				c.mod(r)
			}
			if code, _ := probe(a, r); code != 401 {
				t.Fatalf("want 401, got %d", code)
			}
		})
	}
}

func TestBootstrapLoopbackHostNames(t *testing.T) {
	a, _ := newAuther(t, false)
	for _, host := range []string{"localhost:19850", "LOCALHOST", "127.0.0.1", "[::1]:19850"} {
		r := loopbackReq("/api/v1/status")
		r.Host = host
		if code, _ := probe(a, r); code != 204 {
			t.Fatalf("host %q: want 204, got %d", host, code)
		}
	}
	r := loopbackReq("/api/v1/status")
	r.RemoteAddr = "[::1]:40000"
	r.Host = "[::1]:19850"
	if code, _ := probe(a, r); code != 204 {
		t.Fatalf("ipv6 loopback: want 204, got %d", code)
	}
}

func TestUnauthorizedCarriesChallenge(t *testing.T) {
	a, _ := newAuther(t, true)
	h := a.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("code=%d header=%q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
}

func TestBadTokensRefused(t *testing.T) {
	a, st := newAuther(t, true)
	ctx := context.Background()
	tok, secret, err := a.CreateToken(ctx, "op", domain.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"Bearer nw_wrong", "Bearer ", "Basic " + secret, secret, "Bearer  "} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
		r.Header.Set("Authorization", h)
		if code, _ := probe(a, r); code != 401 {
			t.Fatalf("header %q: want 401, got %d", h, code)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	r.Header.Set("Authorization", "bearer "+secret)
	if code, _ := probe(a, r); code != 204 {
		t.Fatalf("scheme is case-insensitive: got %d", code)
	}
	if err := st.RevokeToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	if code, _ := probe(a, r); code != 401 {
		t.Fatalf("revoked token: want 401, got %d", code)
	}
}

func TestQueryTokenOnlyOnEvents(t *testing.T) {
	a, _ := newAuther(t, true)
	_, secret, err := a.CreateToken(context.Background(), "v", domain.RoleViewer)
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := probe(a, httptest.NewRequest(http.MethodGet, "/api/v1/status?token="+secret, nil)); code != 401 {
		t.Fatalf("query token on /status: want 401, got %d", code)
	}
	if code, role := probe(a, httptest.NewRequest(http.MethodGet, "/api/v1/events?token="+secret, nil)); code != 204 || role != domain.RoleViewer {
		t.Fatalf("query token on /events: code=%d role=%q", code, role)
	}
}

func TestTokenSecretHashedAndTouched(t *testing.T) {
	a, st := newAuther(t, true)
	ctx := context.Background()
	if _, _, err := a.CreateToken(ctx, "", domain.RoleAdmin); err == nil {
		t.Fatal("empty name accepted")
	}
	if _, _, err := a.CreateToken(ctx, "x", domain.Role("root")); err == nil {
		t.Fatal("unknown role accepted")
	}
	tok, secret, err := a.CreateToken(ctx, "x", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if len(secret) != len("nw_")+48 || secret[:3] != "nw_" {
		t.Fatalf("secret shape: %q", secret)
	}
	stored, err := st.ListTokens(ctx)
	if err != nil || len(stored) != 1 {
		t.Fatalf("list: %v %v", stored, err)
	}
	if stored[0].Hash != auth.HashSecret(secret) || stored[0].Hash == secret {
		t.Fatalf("store must hold the SHA-256 of the secret only")
	}
	if stored[0].LastUsed != nil {
		t.Fatal("new token already used")
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	probe(a, r)
	got, err := st.GetTokenByHash(ctx, auth.HashSecret(secret))
	if err != nil || got.ID != tok.ID || got.LastUsed == nil {
		t.Fatalf("last use not recorded: %+v %v", got, err)
	}
	// The next use in the same minute writes nothing; a later one does.
	probe(a, r)
	if again, err := st.GetTokenByHash(ctx, got.Hash); err != nil || !again.LastUsed.Equal(*got.LastUsed) {
		t.Fatalf("last use written again at once: %v, then %v (%v)", got.LastUsed, again.LastUsed, err)
	}
	old := time.Now().UTC().Add(-2 * time.Minute)
	if err := st.TouchToken(ctx, tok.ID, old); err != nil {
		t.Fatal(err)
	}
	probe(a, r)
	if again, err := st.GetTokenByHash(ctx, got.Hash); err != nil || !again.LastUsed.After(old.Add(time.Minute)) {
		t.Fatalf("last use 2 minutes later not recorded: %v (%v)", again.LastUsed, err)
	}
	if !auth.EqualHash(got.Hash, auth.HashSecret(secret)) || auth.EqualHash(got.Hash, "x") {
		t.Fatal("EqualHash")
	}
}

func TestPeerCredIsAdmin(t *testing.T) {
	a, _ := newAuther(t, true)
	if _, _, err := a.CreateToken(context.Background(), "x", domain.RoleViewer); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/tokens", nil)
	r.RemoteAddr = "@"
	r = r.WithContext(auth.WithPeerCred(r.Context()))
	if code, role := probe(a, r); code != 204 || role != domain.RoleAdmin {
		t.Fatalf("same-user socket peer: code=%d role=%q", code, role)
	}
}

func TestNoStoreFailsClosed(t *testing.T) {
	a := &auth.Auther{}
	if code, _ := probe(a, loopbackReq("/api/v1/status")); code != 401 {
		t.Fatalf("no store, loopback: want 401, got %d", code)
	}
	r := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	r.Header.Set("Authorization", "Bearer nw_x")
	if code, _ := probe(a, r); code != 401 {
		t.Fatalf("no store, token: want 401, got %d", code)
	}
	if code, _ := probe(a, loopbackReq("/api/v1/health")); code != 204 {
		t.Fatalf("public path: got %d", code)
	}
	pr := loopbackReq("/api/v1/status")
	pr = pr.WithContext(auth.WithPeerCred(pr.Context()))
	if code, _ := probe(a, pr); code != 204 {
		t.Fatalf("peer cred: got %d", code)
	}
}

func TestPublicPath(t *testing.T) {
	public := []string{"/", "/app.js", "/styles.css", "/status/x", "/api/v1/public/status/x",
		"/api/v1/health", "/api/v1/ready", "/metrics", "/api/v1/metrics"}
	private := []string{"/api/v1/status", "/api/v1/events", "/api/v1/monitors", "/api/v1/monitors/x/pause",
		"/api/v1/groups", "/api/v1/tokens", "/api/v1/tokens/x/revoke", "/api/v1/notify/channels",
		"/api/v1/status-pages", "/api/v1/status-pages/x", "/api/v1/import", "/api/", "/api/v2/x"}
	for _, p := range public {
		if !auth.PublicPath(p) {
			t.Errorf("%s should be public", p)
		}
	}
	for _, p := range private {
		if auth.PublicPath(p) {
			t.Errorf("%s should need a token", p)
		}
	}
}

func TestIsLoopbackAddr(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:19850": true, "[::1]:1": true, "::1": true,
		"0.0.0.0:19850": false, "192.0.2.1:80": false, "localhost:1": false} {
		if got := auth.IsLoopbackAddr(addr); got != want {
			t.Errorf("IsLoopbackAddr(%q)=%v", addr, got)
		}
	}
}

func TestSameUserOverUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	srv, ok := <-accepted
	if !ok {
		t.Fatal("accept failed")
	}
	defer srv.Close()
	uid, err := auth.PeerCredUID(srv)
	if err != nil || uid != uint32(os.Geteuid()) {
		t.Fatalf("uid=%d err=%v", uid, err)
	}
	if !auth.SameUser(srv) {
		t.Fatal("same user not seen")
	}

	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	tc, err := net.Dial("tcp", tl.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	if auth.SameUser(tc) {
		t.Fatal("a TCP connection is never a same-user peer")
	}
	if _, err := auth.PeerCredUID(tc); err == nil {
		t.Fatal("PeerCredUID on TCP should fail")
	}
}
