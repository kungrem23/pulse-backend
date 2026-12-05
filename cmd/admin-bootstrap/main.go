// Bootstrap an admin from a username argument and a password supplied on stdin.
package main

import (
	"bufio"
	"context"
	"fmt"
	"github.com/kungrem23/pulse-backend/internal/config"
	"github.com/kungrem23/pulse-backend/internal/platform/database"
	"github.com/kungrem23/pulse-backend/internal/repository/postgres"
	"github.com/kungrem23/pulse-backend/internal/security"
	"os"
	"strings"
	"unicode/utf8"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: admin-bootstrap USERNAME (password on stdin)")
		os.Exit(1)
	}
	password, e := bufio.NewReader(os.Stdin).ReadString('\n')
	password = strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r")
	if (e != nil && password == "") || utf8.RuneCountInString(password) < 8 || len(password) > 72 {
		fmt.Fprintln(os.Stderr, "password must contain 8+ characters, at most 72 bytes")
		os.Exit(1)
	}
	cfg, e := config.Load()
	if e != nil {
		fail()
	}
	db, e := database.Open(context.Background(), cfg.DatabaseURL)
	if e != nil {
		fail()
	}
	defer db.Close()
	hash, e := security.NewDefaultPasswordManager().Hash(password)
	if e != nil {
		fail()
	}
	if e = postgres.NewAdminRepository(db).Bootstrap(context.Background(), strings.TrimSpace(os.Args[1]), hash); e != nil {
		fail()
	}
	fmt.Println("Administrator created")
}
func fail() { fmt.Fprintln(os.Stderr, "administrator bootstrap failed"); os.Exit(1) }
