// Command stash runs the self-hosted Stash encrypted vault HTTP server.
//
// With no arguments it starts the server. "stash rotate-secret" re-encrypts an existing vault under
// a new master secret.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"stash/internal/config"
	"stash/internal/crypto"
	"stash/internal/server"
	"stash/internal/store"
	"stash/web"
)

func main() {
	var err error
	switch args := os.Args[1:]; {
	case len(args) == 0:
		err = serve()
	case len(args) == 1 && args[0] == "rotate-secret":
		err = rotateSecret()
	default:
		err = errors.New("usage: stash [rotate-secret]")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func vaultExists(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, "stash.db"))
	return err == nil
}

func serve() error {
	cfg, err := config.LoadFromEnv()
	if err != nil {
		return err
	}
	if config.WeakSecret(cfg.Secret) {
		if !vaultExists(cfg.DataDir) {
			return fmt.Errorf("STASH_SECRET: %w", config.ErrWeakSecret)
		}
		log.Println("warning: STASH_SECRET is short enough to guess from a stolen backup; replace it with: stash rotate-secret")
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
		return err
	}
	defer app.Close()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           app.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute, // uploads extend this for as long as data keeps arriving
		IdleTimeout:       2 * time.Minute,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Println("stash listening on", cfg.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Println("shutting down stash")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return <-errCh
	}
}

func rotateSecret() error {
	cfg, err := config.LoadRotationFromEnv()
	if err != nil {
		return err
	}
	if !vaultExists(cfg.DataDir) {
		return fmt.Errorf("no vault found in %s; set STASH_DATA to its data directory", cfg.DataDir)
	}
	encKey, _ := crypto.DeriveKeys(cfg.Secret)
	newKey, _ := crypto.DeriveKeys(cfg.NewSecret)

	st, err := store.New(cfg.DataDir, encKey)
	if errors.Is(err, store.ErrInUse) {
		return fmt.Errorf("%w; stop the server first", err)
	}
	if err != nil {
		return err
	}
	defer st.Close()
	if _, _, err := st.MigrateLegacy(crypto.DeriveLegacyEncKey(cfg.Secret)); err != nil {
		return err
	}
	res, err := st.Rekey(newKey)
	if err != nil {
		return fmt.Errorf("nothing was changed, STASH_SECRET is still the current secret: %w", err)
	}

	fmt.Printf("Re-encrypted %d items and %d files under the new secret.\n", res.Items, res.Files)
	fmt.Printf("Removed %d share links and signed out %d sessions.\n", res.RevokedShares, res.EndedSessions)
	if res.MissingFiles > 0 {
		fmt.Printf("%d files were already missing from disk; their items were kept.\n", res.MissingFiles)
	}
	if res.Unreferenced > 0 {
		fmt.Printf("%d files in %s belong to no item and were left alone.\n", res.Unreferenced, filepath.Join(cfg.DataDir, "blobs"))
	}
	fmt.Println("Now set STASH_SECRET to the new value, remove STASH_NEW_SECRET, and start the server.")
	fmt.Println("Backups made before this still open with the old secret; delete them if it leaked.")
	return nil
}
