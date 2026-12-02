// Command smokeng is the single binary: master server (serve), config
// import/export, and the remote agent mode (DESIGN.md §2).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pelletier/go-toml/v2"

	"github.com/timdebruijn/smokeng/internal/alert"
	"github.com/timdebruijn/smokeng/internal/api"
	"github.com/timdebruijn/smokeng/internal/auth"
	"github.com/timdebruijn/smokeng/internal/config"
	"github.com/timdebruijn/smokeng/internal/probe"
	"github.com/timdebruijn/smokeng/internal/store"
	"github.com/timdebruijn/smokeng/web"
)

// version is stamped at build time from the git tag:
//
//	go build -ldflags "-X main.version=$(git describe --tags --always --dirty)"
//
// A build without it says so rather than claiming a version it does not have.
var version = "dev"

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		if err := serve(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
	case "config":
		if err := configCmd(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
	case "agent":
		if err := agentCmd(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
	case "alerts":
		if err := alertsCmd(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
	case "diag":
		if err := diagCmd(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
	case "version":
		fmt.Printf("smokeng %s %s/%s (%s)\n",
			version, runtime.GOOS, runtime.GOARCH, runtime.Version())
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: smokeng <command>

commands:
  serve                                  run the master: prober, API and web UI
  config import [--prune] FILE           sync the target tree from a TOML file
  config import-smokeping FILE           import a SmokePing Targets file
  config export                          write the target tree as TOML to stdout
  agent add --name N --pubkey K          enrol a remote agent on the master
  agent list                             list enrolled agents
  agent enable|disable|remove ID         change an agent's standing
  agent key [--key PATH]                 create the agent's key if absent, print its public half
  agent run --master URL --agent-id ID   run as a remote measurement node
  alerts replay --rule N --since 30d     show when a rule would have fired over stored history
  diag loss-pattern --target P --since 24h   show whether a target's loss sits at fixed places in the send order
  version                                print version`)
}

func configCmd(args []string) error {
	if len(args) < 1 {
		usage()
		os.Exit(2)
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("config "+sub, flag.ExitOnError)
	dbPath := fs.String("db", "smokeng.db", "path to the SQLite database")
	prune := fs.Bool("prune", false, "delete targets absent from the file instead of disabling them")
	allowUnknownAgents := fs.Bool("allow-unknown-agents", false,
		"accept `agents` entries that name no enrolled agent, reporting them as warnings")
	alsoIPv6 := fs.Bool("also-ipv6", false,
		"import-smokeping: also create a v6 target for every hostname (address families are separate targets)")
	includeRoots := fs.String("include-root", "",
		"import-smokeping: comma-separated directories, besides the file's own, that @include may read from")
	dryRun := fs.Bool("dry-run", false, "import-smokeping: print the translated config instead of writing it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()

	switch sub {
	case "import":
		if fs.NArg() != 1 {
			return errors.New("usage: smokeng config import [--db path] [--prune] [--allow-unknown-agents] FILE")
		}
		data, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			return err
		}
		sum, err := config.Import(ctx, st, data, *prune, *allowUnknownAgents)
		if err != nil {
			return err
		}
		for _, w := range sum.Warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
		fmt.Println(sum)
		return nil
	case "import-smokeping":
		if fs.NArg() != 1 {
			return errors.New("usage: smokeng config import-smokeping [--db path] [--also-ipv6] [--include-root DIR] [--dry-run] TARGETS-FILE")
		}
		// The file form, not the byte form, so @include is followed relative to
		// the file — a real SmokePing install is almost always split across
		// included files.
		f, warnings, err := config.ParseSmokePingFile(fs.Arg(0), *alsoIPv6, splitList(*includeRoots)...)
		// Warnings name what SmokePing expressed that smokeng will not, so
		// they go to stderr even when the import itself fails.
		for _, w := range warnings {
			fmt.Fprintln(os.Stderr, "warning:", w)
		}
		if err != nil {
			return err
		}
		if *dryRun {
			out, err := toml.Marshal(f)
			if err != nil {
				return err
			}
			_, err = os.Stdout.Write(out)
			return err
		}
		// Slaves named in a SmokePing file are by definition not enrolled here
		// yet — the importer warns about each one — so the unknown-agent check
		// would refuse every migration it is meant to enable.
		sum, err := config.Apply(ctx, st, f, *prune, true)
		if err != nil {
			return err
		}
		fmt.Println(sum)
		return nil
	case "export":
		data, err := config.Export(ctx, st)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	default:
		return fmt.Errorf("unknown config subcommand %q", sub)
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	dbPath := fs.String("db", "smokeng.db", "path to the SQLite database")
	listen := fs.String("listen", "127.0.0.1:8080", "listen address")
	insecure := fs.Bool("i-know-this-is-unauthenticated", false,
		"allow listening on a non-loopback address without authentication (DESIGN.md §7.1)")
	externalURL := fs.String("external-url", "",
		"the address others reach this master at, e.g. https://smokeng.example.org. "+
			"Set it when a reverse proxy sits in front: the enrolment command shown in "+
			"the UI has to name the address an agent can reach, not the one whoever is "+
			"looking at the page happened to use")
	trustedProxies := fs.String("trusted-proxies", "",
		"comma-separated CIDRs whose X-Forwarded-For may be believed, e.g. 10.0.0.0/8. "+
			"Affects log lines only: nothing here is authorised on a client address, so "+
			"this buys accurate logs behind a proxy and nothing else")
	tlsCAFiles := fs.String("tls-ca-file", "",
		"comma-separated PEM files whose certificates https probes trust, in addition "+
			"to the system roots. Use this for an internal PKI: it keeps verification "+
			"on, where a target's tls_skip_verify turns it off")
	irttHMACKeys := fs.String("irtt-hmac-keys", "",
		"path to a TOML keyfile mapping irtt \"host:port\" endpoints to their shared "+
			"HMAC secrets, so only this prober may use those servers. The secrets stay "+
			"in this file and never touch the tree, the API or an export")
	defaultRole := fs.String("default-role", "viewer",
		"what an authenticated user holding no grant may do: `viewer` or none. "+
			"It is a setting rather than a consequence, so adding the first grant "+
			"does not silently lock out everyone who could already read")
	metricsPublic := fs.Bool("metrics-public", false,
		"serve /metrics without a session so Prometheus can scrape it")
	webhookFile := fs.String("alert-webhook-file", "",
		"read the alert webhook URL from this file instead of --alert-webhook; the URL is often a credential, and an argument is visible to every local user")
	webhook := fs.String("alert-webhook", "",
		"POST firing and resolved alerts to this URL in Alertmanager's v2 format")
	alertRepeat := fs.Duration("alert-repeat", time.Minute,
		"re-post still-firing alerts this often so Alertmanager does not expire them; only used with --alert-webhook or --alert-webhook-file")
	retentionInterval := fs.Duration("retention-interval", time.Hour,
		"how often to prune measurements past each target's retention_s (retention itself is per target; 0 there keeps forever)")
	oidcIssuer := fs.String("oidc-issuer", "", "OIDC issuer URL; enables authentication")
	oidcClientID := fs.String("oidc-client-id", "", "OIDC client id")
	oidcSecret := fs.String("oidc-client-secret", "",
		"OIDC client secret. A command line is world-readable in /proc, so anyone "+
			"with a shell on this host can read it, and so can anyone who can read "+
			"the unit file; prefer --oidc-client-secret-file")
	oidcSecretFile := fs.String("oidc-client-secret-file", "",
		"path to a file containing the OIDC client secret, so the secret is readable "+
			"only by whoever may read that file. Mutually exclusive with "+
			"--oidc-client-secret")
	oidcRedirect := fs.String("oidc-redirect-url", "",
		"OIDC redirect URL, e.g. https://smokeng.example.org/auth/callback")
	oidcAdminClaim := fs.String("oidc-admin-claim", "groups",
		"ID-token claim listing the user's groups")
	oidcAdminValue := fs.String("oidc-admin-value", "",
		"membership in this group grants admin; required with --oidc-issuer unless --oidc-everyone-is-admin is given")
	oidcEveryoneAdmin := fs.Bool("oidc-everyone-is-admin", false,
		"make every user the identity provider authenticates an administrator, instead of naming a group with --oidc-admin-value")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *oidcIssuer == "" && !isLoopback(*listen) && !*insecure {
		return fmt.Errorf("refusing to listen on non-loopback %q without authentication: "+
			"configure --oidc-issuer, or pass --i-know-this-is-unauthenticated to override", *listen)
	}

	// What can be refused is refused before the database is touched: a start that
	// fails should not have created one.
	if err := checkAdminPolicy(*oidcIssuer, *oidcAdminValue, *oidcEveryoneAdmin); err != nil {
		return err
	}
	webhookURL, err := loadWebhookURL(*webhook, *webhookFile)
	if err != nil {
		return err
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	// Only the master judges series; see DetectPositionalLoss.
	st.DetectPositionalLoss()

	if *externalURL != "" {
		u, err := url.Parse(*externalURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("--external-url must be an absolute URL like https://smokeng.example.org, got %q", *externalURL)
		}
		if u.Path != "" && u.Path != "/" {
			return fmt.Errorf("--external-url is a base address and takes no path, got %q", *externalURL)
		}
		*externalURL = strings.TrimSuffix(*externalURL, "/")
	}

	trusted, err := api.ParseTrustedProxies(*trustedProxies)
	if err != nil {
		return fmt.Errorf("--trusted-proxies: %w", err)
	}

	if err := probe.TrustCAFiles(splitList(*tlsCAFiles)); err != nil {
		return fmt.Errorf("--tls-ca-file: %w", err)
	}
	if err := loadIRTTHMACKeys(*irttHMACKeys); err != nil {
		return fmt.Errorf("--irtt-hmac-keys: %w", err)
	}

	switch auth.Role(*defaultRole) {
	case auth.RoleViewer, auth.RoleNone:
	default:
		return fmt.Errorf("--default-role must be viewer or none, got %q", *defaultRole)
	}

	if *oidcSecretFile != "" {
		if *oidcSecret != "" {
			return fmt.Errorf("--oidc-client-secret and --oidc-client-secret-file both given: " +
				"pass one, so there is no question which secret is in use")
		}
		b, err := readSecretFile(*oidcSecretFile)
		if err != nil {
			return fmt.Errorf("--oidc-client-secret-file: %w", err)
		}
		*oidcSecret = strings.TrimSpace(string(b))
		if *oidcSecret == "" {
			return fmt.Errorf("--oidc-client-secret-file: %s is empty", *oidcSecretFile)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var authenticator *auth.Authenticator
	if *oidcIssuer != "" {
		key, err := st.SessionKey(ctx)
		if err != nil {
			return err
		}
		redirect := *oidcRedirect
		if redirect == "" {
			// Behind a proxy the browser is sent to the external address, not
			// the listen address, so derive it from the one the operator has
			// already told us about rather than making them repeat it.
			if *externalURL != "" {
				redirect = *externalURL + "/auth/callback"
			} else {
				redirect = "http://" + *listen + "/auth/callback"
			}
		}
		authenticator, err = auth.New(ctx, auth.Config{
			Issuer:          *oidcIssuer,
			ClientID:        *oidcClientID,
			ClientSecret:    *oidcSecret,
			RedirectURL:     redirect,
			AdminClaim:      *oidcAdminClaim,
			AdminValue:      *oidcAdminValue,
			EveryoneIsAdmin: *oidcEveryoneAdmin,
			// Cookies may only skip the Secure attribute where the browser
			// would refuse them anyway: local development over plain HTTP.
			//
			// The listen address alone is not enough to decide that. A proxy
			// terminating TLS on the same host leaves smokeng listening on
			// loopback while the browser is on https, and dropping Secure
			// there means the session cookie is one downgrade away from
			// travelling in the clear. When the external address is known, it
			// is what the browser actually used, so it decides.
			Insecure: cookieInsecure(*externalURL, *listen),
			HTTPS:    trusted.ForwardedHTTPS,
		}, key)
		if err != nil {
			return err
		}
		log.Printf("authentication enabled via %s", *oidcIssuer)
		if cookieInsecure(*externalURL, *listen) && len(trusted) == 0 {
			log.Printf("the session cookie is not marked Secure, because nothing says browsers arrive over https; " +
				"behind a proxy that terminates TLS, set --external-url or --trusted-proxies")
		}
	}

	// Rules are always evaluated. They used to be skipped without a webhook,
	// on the grounds that there was nowhere to send the result — but firing
	// state and the transition log are both visible in the UI, so evaluating
	// is useful on its own and a missing webhook now means only that nothing
	// is posted anywhere.
	var notifier alert.Notifier
	var queue *alert.Queue
	if webhookURL != "" {
		if *alertRepeat <= 0 {
			return fmt.Errorf("--alert-repeat must be positive, got %s", *alertRepeat)
		}
		if *webhook != "" {
			log.Printf("warning: --alert-webhook is visible to every local user in the process list; " +
				"if the URL carries a token or password, use --alert-webhook-file")
		}
		// Delivered on its own goroutine: this is called from the loop that
		// writes measurements, and a receiver that is down must not hold it.
		queue = alert.NewQueue(&alert.Webhook{URL: webhookURL}, 64)
		notifier = queue
		log.Printf("alerting enabled, posting to %s (repeating every %s)", alert.RedactURL(webhookURL), *alertRepeat)
	} else {
		log.Printf("alerting evaluated but not delivered: no --alert-webhook or --alert-webhook-file is set")
	}
	alerts := alert.NewManager(st, notifier)

	// Re-post what is still firing on a timer. Observe delivers transitions as
	// they happen, but Alertmanager expires an alert it stops hearing about, so
	// a still-firing condition would read as recovered within its resolve
	// timeout unless we keep repeating it. Nothing to do when no webhook is set:
	// Repeat is a no-op without a notifier, and the log alone never expires.
	if notifier != nil {
		go func() {
			t := time.NewTicker(*alertRepeat)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					alerts.Repeat(ctx)
				}
			}
		}()
	}

	eng, err := probe.NewEngine(st, alerts)
	if err != nil {
		return err
	}
	engDone := make(chan struct{})
	go func() {
		defer close(engDone)
		if err := eng.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("probe engine: %v", err)
		}
	}()

	// Prune measurements past each target's retention on a timer. Retention is
	// per target and 0 (forever) by default, so this is a no-op on an install
	// that has set none — but it always runs, so switching retention on for a
	// target needs no restart.
	if *retentionInterval <= 0 {
		return fmt.Errorf("--retention-interval must be positive, got %s", *retentionInterval)
	}
	go runRetention(ctx, st, *retentionInterval)

	dist, err := web.Dist()
	if err != nil {
		return err
	}
	srv := newHTTPServer(*listen,
		api.New(st, api.Options{
			Alerts: alerts, Auth: authOrNil(authenticator),
			Probe: eng, Version: version, MetricsPublic: *metricsPublic,
			AgentCAs:    probe.LocalCAPEMs(),
			DefaultRole: auth.Role(*defaultRole), ExternalURL: *externalURL,
			TrustedProxies: trusted,
			RestrictHosts:  hostsRestricted(authenticator != nil, *listen),
			Delivery:       queue,
		}, dist))

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("smokeng %s listening on http://%s (db: %s)", version, *listen, *dbPath)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		// A second signal ends the process at once rather than waiting out
		// the intervals being finished.
		stop()
		log.Printf("shutting down")
		// The engine first: it finishes the intervals in progress and flushes
		// its last batch before the store closes, and the UI and the agents'
		// submissions are served meanwhile instead of being down for that long.
		<-engDone
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(sctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		if queue != nil {
			// What the engine's last flush resolved is delivered, not dropped: a
			// resolved alert is not announced again.
			queue.Close(5 * time.Second)
		}
	}
	return nil
}

func authOrNil(a *auth.Authenticator) api.Authenticator {
	if a == nil {
		return nil
	}
	return a
}

// loadWebhookURL returns the webhook URL from the flag or from a file, never
// both, and refuses what cannot be one. Errors do not repeat it: it is often the
// credential.
func loadWebhookURL(flagValue, file string) (string, error) {
	if flagValue != "" && file != "" {
		return "", errors.New("--alert-webhook and --alert-webhook-file both given: pass one")
	}
	raw := flagValue
	if file != "" {
		b, err := readSecretFile(file)
		if err != nil {
			return "", fmt.Errorf("--alert-webhook-file: %w", err)
		}
		if raw = strings.TrimSpace(string(b)); raw == "" {
			return "", fmt.Errorf("--alert-webhook-file: %s is empty", file)
		}
	}
	if raw == "" {
		return "", nil
	}
	if u, err := url.Parse(raw); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("the alert webhook is not an http or https URL with a host")
	}
	return raw, nil
}

// checkAdminPolicy makes the choice of who is an administrator explicit. With
// authentication on and no admin group, every user the provider lets through is
// an admin, which used to be what happened when a flag was left out. It is now
// something to ask for, with a name that says what it does.
func checkAdminPolicy(issuer, adminValue string, everyone bool) error {
	switch {
	case everyone && adminValue != "":
		return errors.New("--oidc-everyone-is-admin and --oidc-admin-value both given: choose one")
	case everyone && issuer == "":
		return errors.New("--oidc-everyone-is-admin does nothing without --oidc-issuer")
	case issuer != "" && adminValue == "" && !everyone:
		return errors.New("--oidc-issuer is set without --oidc-admin-value, which would make every user the " +
			"provider authenticates an administrator. Name the group that may administer with " +
			"--oidc-admin-value, or pass --oidc-everyone-is-admin if that is what you want")
	}
	return nil
}

// newHTTPServer is the listener with the timeouts a server that faces anything
// needs: without them a client that opens a connection and says nothing, or
// trickles a header a byte a minute, holds it until the process runs out of
// them. The body and write windows are wide because an agent uploads up to
// 8 MiB over whatever link it has and a read can stream a large range.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
}

// hostsRestricted reports whether the server should answer only to its own
// names: when it has no authentication, so that a page on another site cannot
// reach the API by pointing a name of its own at loopback. A server that
// authenticates is not exposed that way, and one an operator has deliberately
// opened up on a non-loopback address is reached by whatever names it has.
func hostsRestricted(authEnabled bool, listen string) bool {
	return !authEnabled && isLoopback(listen)
}

// cookieInsecure reports whether the session cookie may go out without the
// Secure attribute: only when nothing suggests a browser will ever carry it
// over TLS.
func cookieInsecure(externalURL, listen string) bool {
	if externalURL != "" {
		return !strings.HasPrefix(externalURL, "https://")
	}
	return isLoopback(listen)
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// splitList turns a comma-separated flag into its non-empty entries. Trailing
// commas and stray spaces are an operator's typo, not a request to open a file
// named "".
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// loadIRTTHMACKeys reads a keyfile mapping irtt endpoints to their shared HMAC
// secrets and installs it. The file is TOML, one entry per line:
//
//	"resolver.gemeentex.nl:2112" = "the-shared-secret"
//	"10.20.0.5:2112"             = "another-secret"
//
// The endpoint is the target's configured host and port — the host as written
// in the target, not its resolved address — so it stays stable across DNS
// changes. An empty path installs nothing. A value starting 0x is hex, as in
// `irtt server --hmac`. On the master these win over keys set in the web UI;
// an agent only ever has this file. They never enter the target tree or an
// export.
// readSecretFile reads a file holding a secret and says so when the file is
// readable by anyone but its owner. It does not refuse: a mode that is wrong
// for one deployment is deliberate in another (a shared group for an operator
// account), and a monitor that will not start is worse than one that starts
// and tells you. But it must not pass in silence — the whole point of moving a
// secret out of the command line is that fewer people can read it, and a
// world-readable file gives that back without anybody noticing.
func readSecretFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil {
		if mode := fi.Mode().Perm(); mode&0o077 != 0 {
			log.Printf("warning: %s holds a secret but is mode %#o; "+
				"anyone who can read it can use the secret (chmod 600)", path, mode)
		}
	}
	return io.ReadAll(f)
}

func loadIRTTHMACKeys(path string) error {
	if path == "" {
		return nil
	}
	data, err := readSecretFile(path)
	if err != nil {
		return err
	}
	var raw map[string]string
	if err := toml.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("not a TOML map of \"host:port\" = \"key\": %w", err)
	}
	m := make(map[string][]byte, len(raw))
	for endpoint, key := range raw {
		b, err := probe.ParseIRTTKey(key)
		if err != nil {
			return fmt.Errorf("endpoint %q: %w", endpoint, err)
		}
		m[endpoint] = b
	}
	probe.SetIRTTHMACKeys(m)
	return nil
}
