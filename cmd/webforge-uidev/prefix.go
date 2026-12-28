package main

import (
	"errors"
	"net/http"
	"strings"
)

func appPrefix(next http.Handler, prefix string) (http.Handler, error) {
	if prefix == "" || prefix == "/" || !strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/") || strings.Contains(prefix, "..") {
		return nil, errors.New("base path must be a clean path prefix such as /app")
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == prefix {
			http.Redirect(w, r, prefix+"/", http.StatusPermanentRedirect)
			return
		}
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		local := r.Clone(r.Context())
		local.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
		if local.URL.RawPath != "" {
			local.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
		}
		if local.URL.Path == "" {
			local.URL.Path = "/"
		}
		next.ServeHTTP(&prefixedResponseWriter{ResponseWriter: w, prefix: prefix}, local)
	}), nil
}

type prefixedResponseWriter struct {
	http.ResponseWriter
	prefix string
	wrote  bool
}

func (w *prefixedResponseWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.wrote = true
	for _, key := range []string{"Location", "HX-Redirect"} {
		if value := w.Header().Get(key); strings.HasPrefix(value, "/") &&
			!strings.HasPrefix(value, w.prefix+"/") && !strings.HasPrefix(value, w.prefix+"?") && value != w.prefix {
			w.Header().Set(key, w.prefix+value)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *prefixedResponseWriter) Write(body []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *prefixedResponseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		if !w.wrote {
			w.WriteHeader(http.StatusOK)
		}
		f.Flush()
	}
}

func (w *prefixedResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
