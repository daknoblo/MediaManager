// Command seed fills a MediaManager database with a synthetic scan run so the UI can be
// reviewed without a Jellyfin server. Development tool; never run it against a
// database you care about.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/daknoblo/MediaManager/cmd/internal/demodata"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/store"
)

func main() {
	out := flag.String("out", "appdata", "data directory to write mediamanager.db into")
	mediaDir := flag.String("media", "", "directory to create empty media files in, for MM_MEDIA_DIR")
	force := flag.Bool("force", false, "overwrite an existing database")
	flag.Parse()

	path := filepath.Join(*out, config.DatabaseFileName)
	if _, err := os.Stat(path); err == nil && !*force {
		log.Fatalf("seed: %s already exists; pass -force to overwrite", path)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Fatalf("seed: %v", err)
	}
	if *force {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				log.Fatalf("seed: %v", err)
			}
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatalf("seed: %v", err)
	}
	st, err := store.Open(path)
	if err != nil {
		log.Fatalf("seed: %v", err)
	}
	defer func() { _ = st.Close() }()

	if err := demodata.Seed(context.Background(), st, path, *mediaDir); err != nil {
		log.Fatalf("seed: %v", err)
	}
	fmt.Printf("seed: wrote %s\n", path)
}
