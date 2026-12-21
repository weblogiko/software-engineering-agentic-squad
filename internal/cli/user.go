package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// openStore opens the Hub database for host-side management, creating the
// private directories if needed.
func openStore(e *Env) (*hub.Store, error) {
	p, err := e.Paths()
	if err != nil {
		return nil, err
	}
	for _, d := range []string{p.Root, p.DataDir} {
		if err := secrets.EnsureDir(d); err != nil {
			return nil, err
		}
	}
	return hub.Open(p.HubDB)
}

// readPassword gets a password without it ever appearing in arguments:
// from stdin with --password-stdin, otherwise from the terminal (twice when confirm).
func readPassword(e *Env, fromStdin, confirm bool) (string, error) {
	if fromStdin {
		line, err := bufio.NewReader(e.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("no password on stdin")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	if !e.IsTerminal() {
		return "", usageErr("not a terminal: pass --password-stdin and send the password on stdin")
	}
	pw, err := e.prompter().Secret("Password")
	if err != nil {
		return "", err
	}
	if confirm {
		again, err := e.prompter().Secret("Repeat password")
		if err != nil {
			return "", err
		}
		if again != pw {
			return "", errors.New("passwords do not match")
		}
	}
	return pw, nil
}

func runUser(_ context.Context, e *Env, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand (add, passwd, remove, list)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "add", "passwd", "remove", "list", "role":
	default:
		return usageErr("unknown subcommand %q", sub)
	}
	fs := newFlagSet("user "+sub, e)
	role := fs.String("role", "viewer", "viewer or operator (add, role)")
	stdin := fs.Bool("password-stdin", false, "read the password from stdin (add, passwd)")
	// Allow the name before or after the flags.
	var name string
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		name, rest = rest[0], rest[1:]
	}
	if err := parseFlags(fs, rest); err != nil {
		return err
	}
	if name == "" && fs.NArg() == 1 {
		name = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return usageErr("unexpected arguments: %v", fs.Args())
	}
	if sub != "list" && name == "" {
		return usageErr("missing user name")
	}

	store, err := openStore(e)
	if err != nil {
		return err
	}
	defer store.Close()

	switch sub {
	case "add":
		r := hub.Role(*role)
		if !r.Valid() {
			return usageErr("%v", hub.ErrBadRole)
		}
		pw, err := readPassword(e, *stdin, true)
		if err != nil {
			return err
		}
		u, err := store.AddUser(name, r, pw)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "added %s (%s)\n", u.Username, u.Role)
	case "passwd":
		pw, err := readPassword(e, *stdin, true)
		if err != nil {
			return err
		}
		if err := store.SetPassword(name, pw); err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "password changed for %s; all their sessions were ended\n", name)
	case "role":
		if err := store.SetRole(name, hub.Role(*role)); err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "%s is now %s; their sessions were ended\n", name, *role)
	case "remove":
		if err := store.RemoveUser(name); err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "removed %s\n", name)
	case "list":
		users, err := store.ListUsers()
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(e.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "USER\tROLE\tCREATED")
		for _, u := range users {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", u.Username, u.Role, u.CreatedAt.Format("2006-01-02"))
		}
		return tw.Flush()
	}
	return nil
}
