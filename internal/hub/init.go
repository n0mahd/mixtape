package hub

import (
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/keystore"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// InitUsage is the CLI help text for `mxtp hub init`.
const InitUsage = `usage: mxtp hub init (--public-url <url> | --local) [options]

Options:
  --public-url <url>                      Public HTTPS origin for passkeys (e.g. https://hub.example.com)
  --local                                 Local-only testing mode (sets public_url = http://localhost:<port>)
  --bind <addr>                           TCP listen address (default: 127.0.0.1:7443)
  --knowledge <path>                      Knowledge git repo path (default: ~/Knowledge; initialized if missing)
  --config <path>                         Output hub.toml path (default: ~/.config/mixtape/hub.toml)
  --state-dir <path>                      Optional state directory override
  --force                                 Overwrite an existing hub.toml

Optional stable-hostname outbound tunnel (choose at most one):
  --tunnel-cloudflare-token-file <path>   Named Cloudflare Tunnel token file (mode 0600)
  --tunnel-cloudflare-token-env <var>     Named Cloudflare Tunnel token env var name
  --relay-url <url>                       Mixtape relay URL (e.g. https://relay.example.com)
  --relay-subdomain <slug>                Assigned stable subdomain slug on the relay
  --relay-token-file <path>               Relay bearer token file (mode 0600)`

// InitReport summarizes what `mxtp hub init` created or reused.
type InitReport struct {
	ConfigPath        string
	KnowledgePath     string
	KnowledgeCreated  bool
	StateDir          string
	PublicURL         string
	Bind              netip.AddrPort
	TokenFileReminder string
}

type initTunnel struct {
	provider       string
	cfTokenFile    string
	cfTokenEnv     string
	relayURL       string
	relaySubdomain string
	relayTokenFile string
}

type initOptions struct {
	publicURL string
	local     bool
	bind      string
	knowledge string
	config    string
	stateDir  string
	force     bool
	tunnel    *initTunnel
}

func parseInitArgs(args []string) (initOptions, error) {
	opts := initOptions{
		bind:      DefaultPasskeyBind,
		knowledge: "~/Knowledge",
	}
	var (
		cfFile, cfEnv            string
		relayURL, relaySub, rTok string
	)
	nextVal := func(i *int, msg string) (string, error) {
		*i++
		if *i >= len(args) {
			return "", errors.New(msg)
		}
		return args[*i], nil
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--public-url":
			v, err := nextVal(&i, "--public-url requires a URL")
			if err != nil {
				return opts, err
			}
			opts.publicURL = v
		case "--local":
			opts.local = true
		case "--bind":
			v, err := nextVal(&i, "--bind requires an IP:port address")
			if err != nil {
				return opts, err
			}
			opts.bind = v
		case "--knowledge":
			v, err := nextVal(&i, "--knowledge requires a directory path")
			if err != nil {
				return opts, err
			}
			opts.knowledge = v
		case "--config":
			v, err := nextVal(&i, "--config requires a file path")
			if err != nil {
				return opts, err
			}
			opts.config = v
		case "--state-dir":
			v, err := nextVal(&i, "--state-dir requires a directory path")
			if err != nil {
				return opts, err
			}
			opts.stateDir = v
		case "--force":
			opts.force = true
		case "--tunnel-cloudflare-token-file":
			v, err := nextVal(&i, "--tunnel-cloudflare-token-file requires a path")
			if err != nil {
				return opts, err
			}
			cfFile = v
		case "--tunnel-cloudflare-token-env":
			v, err := nextVal(&i, "--tunnel-cloudflare-token-env requires an env var name")
			if err != nil {
				return opts, err
			}
			cfEnv = v
		case "--relay-url":
			v, err := nextVal(&i, "--relay-url requires a URL")
			if err != nil {
				return opts, err
			}
			relayURL = v
		case "--relay-subdomain":
			v, err := nextVal(&i, "--relay-subdomain requires a slug")
			if err != nil {
				return opts, err
			}
			relaySub = v
		case "--relay-token-file":
			v, err := nextVal(&i, "--relay-token-file requires a path")
			if err != nil {
				return opts, err
			}
			rTok = v
		default:
			return opts, fmt.Errorf("unknown option %q\n%s", args[i], InitUsage)
		}
	}

	if opts.local && opts.publicURL != "" {
		return opts, errors.New("cannot combine --local and --public-url")
	}
	if !opts.local && opts.publicURL == "" {
		return opts, fmt.Errorf("specify --public-url <https://...> or --local\n%s", InitUsage)
	}

	hasCF := cfFile != "" || cfEnv != ""
	hasRelay := relayURL != "" || relaySub != "" || rTok != ""
	if hasCF && hasRelay {
		return opts, errors.New("cannot configure both Cloudflare and Relay tunnels at the same time")
	}
	if hasCF {
		if cfFile != "" && cfEnv != "" {
			return opts, errors.New("specify either --tunnel-cloudflare-token-file or --tunnel-cloudflare-token-env, not both")
		}
		opts.tunnel = &initTunnel{provider: "cloudflare", cfTokenFile: cfFile, cfTokenEnv: cfEnv}
	} else if hasRelay {
		if relayURL == "" || relaySub == "" || rTok == "" {
			return opts, errors.New("relay tunnel requires all three of --relay-url, --relay-subdomain, and --relay-token-file")
		}
		opts.tunnel = &initTunnel{
			provider:       "relay",
			relayURL:       relayURL,
			relaySubdomain: relaySub,
			relayTokenFile: rTok,
		}
	}
	return opts, nil
}

func renderInitTOML(bind netip.AddrPort, knowledge, publicURL, stateDir string, tun *initTunnel) string {
	var b strings.Builder
	b.WriteString("# Generated by `mxtp hub init`\n")
	b.WriteString("auth = \"passkey\"\n")
	fmt.Fprintf(&b, "bind = %s\n", strconv.Quote(bind.String()))
	fmt.Fprintf(&b, "knowledge = %s\n", strconv.Quote(knowledge))
	fmt.Fprintf(&b, "public_url = %s\n", strconv.Quote(publicURL))
	if stateDir != "" {
		fmt.Fprintf(&b, "state_dir = %s\n", strconv.Quote(stateDir))
	}
	if tun != nil {
		b.WriteString("\n[tunnel]\n")
		fmt.Fprintf(&b, "provider = %s\n", strconv.Quote(tun.provider))
		if tun.provider == "cloudflare" {
			if tun.cfTokenFile != "" {
				fmt.Fprintf(&b, "token_file = %s\n", strconv.Quote(tun.cfTokenFile))
			} else {
				fmt.Fprintf(&b, "token_env = %s\n", strconv.Quote(tun.cfTokenEnv))
			}
		} else {
			fmt.Fprintf(&b, "relay_url = %s\n", strconv.Quote(tun.relayURL))
			fmt.Fprintf(&b, "subdomain = %s\n", strconv.Quote(tun.relaySubdomain))
			fmt.Fprintf(&b, "token_file = %s\n", strconv.Quote(tun.relayTokenFile))
		}
	}
	return b.String()
}

// RunInit executes `mxtp hub init`, initializing a starter Knowledge repo,
// PQ keystore, and mode-0600 `hub.toml`.
func RunInit(home string, args []string) (InitReport, error) {
	opts, err := parseInitArgs(args)
	if err != nil {
		return InitReport{}, err
	}
	bind, err := netip.ParseAddrPort(opts.bind)
	if err != nil {
		return InitReport{}, fmt.Errorf("--bind %q isn't a valid IP:port address (such as %s)", opts.bind, DefaultPasskeyBind)
	}
	pubURL := opts.publicURL
	if opts.local {
		pubURL = fmt.Sprintf("http://localhost:%d", bind.Port())
	}

	cfgPath := ConfigPath(home)
	if opts.config != "" {
		cfgPath = ExpandPath(home, opts.config)
	}
	if info, lErr := os.Lstat(cfgPath); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return InitReport{}, fmt.Errorf("%s is a symlink; refusing to overwrite (pass a regular file path)", cfgPath)
		}
		if !opts.force {
			return InitReport{}, fmt.Errorf("%s already exists (pass --force to overwrite)", cfgPath)
		}
	}

	tomlText := renderInitTOML(bind, opts.knowledge, pubURL, opts.stateDir, opts.tunnel)
	parsed, err := ParseConfigTOML([]byte(tomlText))
	if err != nil {
		return InitReport{}, fmt.Errorf("generated config isn't valid: %w", err)
	}
	if _, err := ValidateConfig(parsed); err != nil {
		return InitReport{}, err
	}

	tokenReminder := ""
	if opts.tunnel != nil {
		rawPath := opts.tunnel.cfTokenFile
		if opts.tunnel.provider == "relay" {
			rawPath = opts.tunnel.relayTokenFile
		}
		if rawPath != "" {
			resolved := ExpandPath(home, rawPath)
			if _, statErr := os.Lstat(resolved); statErr == nil { // #nosec G703 -- operator-configured CLI tunnel token path
				tok, rErr := relay.ReadTokenFile(resolved)
				if rErr != nil {
					return InitReport{}, rErr
				}
				tok.Zero()
			} else if errors.Is(statErr, os.ErrNotExist) {
				tokenReminder = resolved
			} else {
				return InitReport{}, fmt.Errorf("can't inspect tunnel token file %s: %w", resolved, statErr)
			}
		}
	}

	knowledgePath := ExpandPath(home, opts.knowledge)
	knowledgeCreated := false
	if _, gitErr := os.Stat(filepath.Join(knowledgePath, ".git")); gitErr == nil { // #nosec G703 -- operator-configured CLI knowledge repo path
		repo, oErr := git.Open(knowledgePath)
		if oErr != nil {
			return InitReport{}, fmt.Errorf("existing %s isn't a usable git repo: %w", knowledgePath, oErr)
		}
		ignoreErr(repo.Close())
	} else if isMissingOrEmptyDir(knowledgePath) {
		repo, iErr := git.InitStarter(knowledgePath)
		if iErr != nil {
			return InitReport{}, fmt.Errorf("can't initialize %s: %w", knowledgePath, iErr)
		}
		ignoreErr(repo.Close())
		knowledgeCreated = true
	} else {
		return InitReport{}, fmt.Errorf("%s exists and is not a git repository; pass a different --knowledge path or run `git init` there first", knowledgePath)
	}

	stateDir := ResolveStateDir(home, parsed)
	if _, ksErr := keystore.OpenOrInit(stateDir); ksErr != nil {
		return InitReport{}, fmt.Errorf("can't initialize post-quantum keystore in %s: %w", stateDir, ksErr)
	}

	if parent := filepath.Dir(cfgPath); parent != "" {
		if _, statErr := os.Stat(parent); errors.Is(statErr, os.ErrNotExist) {
			if mkErr := os.MkdirAll(parent, 0o700); mkErr != nil {
				return InitReport{}, fmt.Errorf("can't create %s: %w", parent, mkErr)
			}
		}
	}
	if err := safefs.WriteAtomicPath(cfgPath, []byte(tomlText), 0o600); err != nil {
		return InitReport{}, fmt.Errorf("can't write %s: %w", cfgPath, err)
	}

	return InitReport{
		ConfigPath:        cfgPath,
		KnowledgePath:     knowledgePath,
		KnowledgeCreated:  knowledgeCreated,
		StateDir:          stateDir,
		PublicURL:         pubURL,
		Bind:              bind,
		TokenFileReminder: tokenReminder,
	}, nil
}

func isMissingOrEmptyDir(path string) bool {
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && len(entries) == 0
}

// RunInitCLI handles `mxtp hub init` output formatting.
func RunInitCLI(home string, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		writeLine(stdout, InitUsage)
		return 0
	}
	report, err := RunInit(home, args)
	if err != nil {
		writeLine(stderr, "mxtp hub init: "+err.Error())
		return 1
	}
	if report.KnowledgeCreated {
		writeLine(stdout, fmt.Sprintf("Initialized starter knowledge repository at %s (branch main).", report.KnowledgePath))
	} else {
		writeLine(stdout, fmt.Sprintf("Using existing knowledge repository at %s.", report.KnowledgePath))
	}
	writeLine(stdout, fmt.Sprintf("Wrote %s (mode 0600, auth = \"passkey\", bind = %s, public_url = %s).", report.ConfigPath, report.Bind, report.PublicURL))
	if report.TokenFileReminder != "" {
		writeLine(stdout, fmt.Sprintf("\nNote: create your tunnel token file before starting the hub:\n\n  install -m 600 /dev/null %s\n  # then write your tunnel token into it", report.TokenFileReminder))
	}
	writeLine(stdout, fmt.Sprintf("\nNext step:\n\n  mxtp hub\n\nOn first start with no passkey yet, `mxtp hub` prints a one-time 15-minute setup link for %s.", report.PublicURL))
	return 0
}
