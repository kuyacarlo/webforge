package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Every screen renders with sample data and no bracketed placeholders.
func TestEveryScreenRenders(t *testing.T) {
	a, h := build(slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(h)
	defer srv.Close()
	id := func(name string) string {
		w, err := a.st.WorkspaceByName(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(w.ID, 10)
	}
	pp, fs := id("para-po"), id("freestack")
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	bracket := regexp.MustCompile(`\[[A-Z][A-Z ]+\]`)
	for path, want := range map[string]string{
		"/":                   "mangalake-etl",
		"/welcome":            "Start your first workspace",
		"/new":                "Resolved config",
		"/w/" + fs + "/build": "Open when ready",
		"/w/" + fs:            "freestack",
		"/w/" + pp:            "3000-para-po.ws.kuyacarlo.dev",
		"/w/" + pp + "/ide":   "Editor for para-po",
		"/w/" + pp + "/idle":  "Idle for 25 min",
		"/settings":           "DATABASE_URL",
		"/admin":              "Force stop",
		"/signed-out":         "You're signed out",
		"/login":              "Continue with Forgejo",
		"/nope":               "This page doesn't exist",
	} {
		resp, err := noRedirect.Get(srv.URL + path)
		if path == "/login" {
			req, _ := http.NewRequest("GET", srv.URL+path, nil)
			req.AddCookie(&http.Cookie{Name: signedOutCk, Value: "1"})
			resp, err = noRedirect.Do(req)
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		body := string(b)
		if !strings.Contains(body, want) {
			t.Errorf("%s (%d): missing %q", path, resp.StatusCode, want)
		}
		if m := bracket.FindString(body); m != "" {
			t.Errorf("%s: placeholder %s", path, m)
		}
	}
}

// The fake stream speaks the engine's JSON SSE format.
func TestStreamIsEngineShaped(t *testing.T) {
	a, h := build(slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv := httptest.NewServer(h)
	defer srv.Close()
	w, _ := a.st.WorkspaceByName(context.Background(), "freestack")
	resp, err := http.Get(srv.URL + "/api/workspaces/" + strconv.FormatInt(w.ID, 10) + "/build/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	var got []string
	for sc.Scan() && len(got) < 2 {
		if strings.HasPrefix(sc.Text(), "data: ") {
			got = append(got, sc.Text())
		}
	}
	if len(got) < 2 || got[0] != `data: {"step":"clone"}` || !strings.HasPrefix(got[1], `data: {"line":`) {
		t.Fatalf("stream data = %v", got)
	}
}

// Sign-out needs the CSRF token and lands on /signed-out; then pages redirect to /login.
func TestSignOutFlow(t *testing.T) {
	srv := httptest.NewServer(newServer(slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, _ := c.PostForm(srv.URL+"/auth/logout", url.Values{})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without token = %d", resp.StatusCode)
	}
	resp, _ = c.PostForm(srv.URL+"/auth/logout", url.Values{"csrf_token": {csrfToken}})
	if resp.Header.Get("Location") != "/signed-out" {
		t.Fatalf("logout = %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	req, _ := http.NewRequest("GET", srv.URL+"/", nil)
	req.AddCookie(resp.Cookies()[0])
	resp, _ = c.Do(req)
	if resp.Header.Get("Location") != "/login" {
		t.Fatalf("signed-out dashboard = %s", resp.Header.Get("Location"))
	}
}
