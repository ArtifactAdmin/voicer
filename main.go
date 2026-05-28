package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"

	"voicer/internal/server"
)

//go:embed web/*
var webAssets embed.FS

func main() {
	port := envOrDefault("PORT", "8080")

	staticFS, err := fs.Sub(webAssets, "web")
	if err != nil {
		log.Fatalf("load embedded frontend: %v", err)
	}

	app, err := server.New(server.Config{
		Port:     port,
		PublicIP: os.Getenv("WEBRTC_PUBLIC_IP"),
	}, http.FS(staticFS))
	if err != nil {
		log.Fatalf("create server: %v", err)
	}

	addr := ":" + port
	log.Printf("voicer listening on http://localhost:%s", port)
	if err := http.ListenAndServe(addr, app.Handler()); err != nil {
		log.Fatalf("listen: %v", err)
	}
}

func envOrDefault(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}
