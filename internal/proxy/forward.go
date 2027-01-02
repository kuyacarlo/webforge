package proxy

import (
	"html/template"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"webforge/internal/core"
)

const ideTokenCookie = "vscode-tkn"

// forward proxies HTTP and WebSocket traffic to the container. Our cookies
// never reach user content; the IDE gets its connection token injected.
func (h *Handler) forward(w http.ResponseWriter, r *http.Request, ws core.Workspace, t target, addr string) {
	ide := t.Port == 0
	strip := []string{"__Host-webforge_ws", "webforge_ws", h.o.SessionCookie, ideTokenCookie}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "http", Host: addr})
			pr.SetXForwarded()
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Set("X-Forwarded-Proto", h.scheme())
			stripCookies(pr.Out.Header, strip)
			if ide {
				pr.Out.AddCookie(&http.Cookie{Name: ideTokenCookie, Value: h.o.IDEToken(ws)})
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			sanitizeSetCookies(resp.Header, ide)
			return nil
		},
		Transport: h.o.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			h.o.Logger.Warn("proxy: upstream error", "workspace", ws.Name, "port", t.Port, "err", err)
			h.page(w, r, http.StatusBadGateway, "Not reachable", "Nothing answered on this port.")
		},
	}
	rp.ServeHTTP(w, r)
}

// stripCookies removes the named cookies from a Cookie header, keeping the rest.
func stripCookies(hdr http.Header, names []string) {
	var keep []string
	for _, line := range hdr.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			part = strings.TrimSpace(part)
			name, _, _ := strings.Cut(part, "=")
			if part != "" && !contains(names, name) {
				keep = append(keep, part)
			}
		}
	}
	hdr.Del("Cookie")
	if len(keep) > 0 {
		hdr.Set("Cookie", strings.Join(keep, "; "))
	}
}

// sanitizeSetCookies stops user content from planting parent-domain cookies
// (Domain is dropped, making them host-only) or overwriting our cookies.
func sanitizeSetCookies(hdr http.Header, ide bool) {
	lines := hdr.Values("Set-Cookie")
	if len(lines) == 0 {
		return
	}
	hdr.Del("Set-Cookie")
	for _, line := range lines {
		parts := strings.Split(line, ";")
		name, _, _ := strings.Cut(strings.TrimSpace(parts[0]), "=")
		if name == "__Host-webforge_ws" || name == "webforge_ws" || (ide && name == ideTokenCookie) {
			continue
		}
		kept := parts[:1]
		for _, attr := range parts[1:] {
			key, _, _ := strings.Cut(strings.TrimSpace(attr), "=")
			if !strings.EqualFold(key, "domain") {
				kept = append(kept, attr)
			}
		}
		hdr.Add("Set-Cookie", strings.Join(kept, ";"))
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

var pageTmpl = template.Must(template.New("page").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · WebForge</title></head>
<body><main><h1>{{.Title}}</h1><p>{{.Detail}}</p><p><a href="{{.Dashboard}}">Back to dashboard</a></p></main></body></html>
`))

// page writes an error page (HTML for browsers, text otherwise) unless the
// dashboard supplied its own renderer.
func (h *Handler) page(w http.ResponseWriter, r *http.Request, status int, title, detail string) {
	if h.o.ErrorPage != nil {
		h.o.ErrorPage(w, r, status, title, detail)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(title + ": " + detail + "\n"))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = pageTmpl.Execute(w, map[string]string{
		"Title": title, "Detail": detail,
		"Dashboard": h.scheme() + "://" + h.dashHost + portSuffix(r.Host) + h.o.DashboardPath + "/",
	})
}
