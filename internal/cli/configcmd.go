package cli

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
)

// runConfig is `squad config`. It changes host settings only: which one AI
// platform a Sweep launches, and how long one Agent Run may last (ADR 0003).
func runConfig(ctx context.Context, e *Env, args []string) error {
	if len(args) == 0 {
		return usageErr("missing subcommand (platform or timeout)")
	}
	if args[0] == "-h" || args[0] == "--help" {
		return flag.ErrHelp
	}
	switch args[0] {
	case "platform":
		return runConfigPlatform(ctx, e, args[1:])
	case "timeout":
		return runConfigTimeout(e, args[1:])
	default:
		return usageErr("unknown subcommand %q", args[0])
	}
}

// runConfigTimeout prints how long one Agent Run may last, or sets it.
// With no argument it prints the current value. A duration is whole minutes
// (360), or 6h, 90m, or 1h30m.
func runConfigTimeout(e *Env, args []string) error {
	fs := newFlagSet("config timeout", e)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 1 {
		return usageErr("unexpected arguments: %v", fs.Args())
	}
	var n int
	set := fs.NArg() == 1
	if set {
		parsed, err := config.ParseRunTimeout(fs.Arg(0))
		if err != nil {
			return usageErr("%v", err)
		}
		n = parsed
	}
	p, err := e.Paths()
	if err != nil {
		return err
	}
	host, exists, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("no host config yet; run `squad init`")
	}
	if !set {
		fmt.Fprintln(e.Stdout, config.FormatRunTimeout(host.RunTimeoutMinutes))
		return nil
	}
	host.RunTimeoutMinutes = n
	if err := config.Save(p.ConfigFile, host); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "One agent may run for %s\n", config.FormatRunTimeout(n))
	return nil
}

// runConfigPlatform prints the enabled platform, or switches to the named one
// after the same login check `squad init` runs. A failed check leaves the
// host config as it was.
func runConfigPlatform(ctx context.Context, e *Env, args []string) error {
	fs := newFlagSet("config platform", e)
	pathFlag := fs.String("path", "", "absolute path of that platform's CLI")
	name, rest := "", args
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
	if name != "" && !isKnownPlatform(name) {
		return usageErr("unknown platform %q (known: %s)", name, strings.Join(config.KnownPlatforms, ", "))
	}
	if *pathFlag != "" && name == "" {
		return usageErr("--path needs a platform name")
	}

	p, err := e.Paths()
	if err != nil {
		return err
	}
	host, exists, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("no host config yet; run `squad init`")
	}
	if name == "" {
		return printPlatform(e, host)
	}
	pc, err := platformPath(ctx, e, host, name, *pathFlag)
	if err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Checking %s:\n", name)
	var failed []string
	for _, c := range platformChecks(ctx, e, name, pc) {
		fmt.Fprintf(e.Stdout, "  [%s] %s%s\n", strings.ToUpper(c.Status), c.Name, detail(c.Detail))
		if c.Status == api.CheckFail {
			failed = append(failed, c.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("%s is not ready (%s); the host config was not changed", name, strings.Join(failed, "; "))
	}
	if host.Platforms == nil {
		host.Platforms = map[string]config.PlatformConfig{}
	}
	for k, other := range host.Platforms {
		other.Enabled = false
		host.Platforms[k] = other
	}
	pc.Enabled = true
	host.Platforms[name] = pc
	if err := config.Save(p.ConfigFile, host); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "AI platform is %s\n", name)
	return nil
}

func printPlatform(e *Env, host config.Config) error {
	on := host.EnabledPlatforms()
	switch len(on) {
	case 0:
		return fmt.Errorf("no AI platform is enabled")
	case 1:
		fmt.Fprintln(e.Stdout, on[0])
		if path := host.Platforms[on[0]].Path; path != "" {
			fmt.Fprintln(e.Stdout, path)
		}
		return nil
	default:
		return fmt.Errorf("the host config enables more than one AI platform (%s)", strings.Join(on, ", "))
	}
}

// platformPath is the CLI path to store for name. An empty Grok path is
// filled by discovery. The caller's --path replaces either.
func platformPath(ctx context.Context, e *Env, host config.Config, name, flag string) (config.PlatformConfig, error) {
	pc := host.Platforms[name]
	if flag == "" {
		if name == "grok" && pc.Path == "" {
			pc.Path = discoverGrok(ctx, e)
		}
		return pc, nil
	}
	if name == "grok" {
		resolved, err := resolveGrokPath(ctx, e, flag)
		if err != nil {
			return config.PlatformConfig{}, usageErr("--path: %v", err)
		}
		pc.Path = resolved
		return pc, nil
	}
	if !filepath.IsAbs(flag) {
		return config.PlatformConfig{}, usageErr("--path must be absolute")
	}
	pc.Path = flag
	return pc, nil
}
