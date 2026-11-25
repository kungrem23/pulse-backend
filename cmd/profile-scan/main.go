package main

import (
	"context"
	"fmt"
	"github.com/kungrem23/pulse-backend/internal/config"
	"github.com/kungrem23/pulse-backend/internal/platform/database"
	"github.com/kungrem23/pulse-backend/internal/repository/postgres"
	"github.com/kungrem23/pulse-backend/internal/textpolicy"
	"os"
)

func main() {
	cfg, e := config.Load()
	if e != nil {
		fail()
	}
	ctx := context.Background()
	db, e := database.Open(ctx, cfg.DatabaseURL)
	if e != nil {
		fail()
	}
	defer db.Close()
	n, e := postgres.NewReleaseRepository(db, textpolicy.Default()).ScanProfiles(ctx)
	if e != nil {
		fail()
	}
	fmt.Printf("Scanned %d profiles\n", n)
}
func fail() { fmt.Fprintln(os.Stderr, "profile scan failed"); os.Exit(1) }
