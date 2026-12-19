package main

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"net/http"
	"strconv"
	"time"
)

//go:embed web/*
var webAssets embed.FS

var indexTemplate = template.Must(template.ParseFS(webAssets, "web/index.html"))

func withResponseHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

func addWebRoutes(mux *http.ServeMux, threshold float64, model string, models []string) {
	var index bytes.Buffer
	data := struct {
		Threshold, Model string
		Models           []string
	}{
		Threshold: strconv.FormatFloat(threshold, 'g', -1, 64),
		Model:     model,
		Models:    models,
	}
	if err := indexTemplate.Execute(&index, data); err != nil {
		panic(err)
	}
	files, err := fs.Sub(webAssets, "web")
	if err != nil {
		panic(err)
	}
	serve := http.FileServerFS(files)
	page := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(index.Bytes()))
			return
		}
		serve.ServeHTTP(w, r)
	})
	mux.Handle("GET /{$}", page)
	mux.Handle("GET /app.css", page)
	mux.Handle("GET /app.js", page)
}
