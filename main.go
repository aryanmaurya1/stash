// Command stash runs the self-hosted Stash encrypted vault HTTP server.
package main

import (
	"log"
	"net/http"
	"time"

	"stash/internal/config"
	"stash/internal/server"
	"stash/web"
)

func main() {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		log.Fatal(err)
	}

	app, err := server.Open(
		cfg.DataDir,
		cfg.User,
		cfg.PasswordHash,
		cfg.Secret,
		cfg.MaxUploadBytes,
		cfg.TrustedProxy,
		web.Assets,
	)
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	log.Println("stash listening on", cfg.Addr)
	log.Fatal(srv.ListenAndServe())
}
