package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/daknoblo/MediaManager/internal/audit"
	"github.com/daknoblo/MediaManager/internal/auth"
	"github.com/daknoblo/MediaManager/internal/config"
	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

const userUsage = `  mediamanager user list
  mediamanager user set-role <email> <admin|user|none> [modules]
  mediamanager user login-link <email>
`

var errUserUsage = errors.New("usage:\n" + strings.TrimSpace(userUsage))

// userCommand is the way back in when Cloudflare Access is unavailable or
// nobody holds the administrator role. It needs a shell on the server and works
// on the database directly, whether or not the server is running.
func userCommand(ctx context.Context, dataDir string, args []string, out io.Writer) error {
	want := map[string]int{"list": 1, "set-role": 3, "login-link": 2}
	if len(args) == 0 || want[args[0]] != len(args) && (args[0] != "set-role" || len(args) != 4) {
		return errUserUsage
	}
	var role domain.Role
	var modules []domain.Permission // nil leaves them as they are
	if args[0] == "set-role" {
		var err error
		if role, err = auth.ParseRole(args[2]); err != nil {
			return err
		}
		if len(args) == 4 {
			if role != domain.RoleUser {
				return errors.New("only the role user has modules")
			}
			if modules, err = auth.ParseModules(args[3]); err != nil {
				return err
			}
		}
	}
	path := filepath.Join(dataDir, config.DatabaseFileName)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("no database in %s; start the server once first: %w", dataDir, err)
	}
	// "docker exec" runs as root; files created that way would lock the server out.
	if err := dropRoot(dataDir); err != nil {
		return err
	}
	st, err := store.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	accounts := auth.NewAccounts(st, audit.New(st, slog.New(slog.NewTextHandler(os.Stderr, nil))))

	switch args[0] {
	case "list":
		return listUsers(ctx, accounts, out)
	case "set-role":
		if err := accounts.SetRole(ctx, args[1], role, modules); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "%s now has the role %s.\n", args[1], args[2])
		return err
	default:
		token, err := accounts.CreateLoginLink(ctx, args[1])
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("no account for %s; create it with: user set-role %s admin", args[1], args[1])
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, `Open this link once within %d minutes, on the direct port and not through Cloudflare:

  http://127.0.0.1:8103/auth/link?token=%s

Adjust address and port if yours differ. The session lasts %d hours.
`, int(auth.LoginLinkTTL/time.Minute), token, int(auth.SessionTTL/time.Hour))
		return err
	}
}

func listUsers(ctx context.Context, accounts *auth.Accounts, out io.Writer) error {
	users, err := accounts.List(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	lines := []string{"EMAIL\tROLE\tMODULES\tSTATE\tLAST SEEN"}
	for _, u := range users {
		role, modules, state, seen := "-", "-", "active", "never"
		switch {
		case u.Role == domain.RoleAdmin:
			role, modules = string(u.Role), "all"
		case u.Role == domain.RoleUser:
			role = string(u.Role)
			if len(u.Modules) > 0 {
				modules = strings.Trim(strings.ReplaceAll(fmt.Sprint(u.Modules), " ", ","), "[]")
			}
		}
		switch {
		case u.Disabled:
			state = "disabled"
		case u.Waiting():
			state = "waiting"
		}
		if u.LastSeen != nil {
			seen = u.LastSeen.UTC().Format(time.RFC3339)
		}
		lines = append(lines, strings.Join([]string{u.Email, role, modules, state, seen}, "\t"))
	}
	if _, err := io.WriteString(w, strings.Join(lines, "\n")+"\n"); err != nil {
		return err
	}
	return w.Flush()
}
