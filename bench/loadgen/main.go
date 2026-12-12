// Command loadgen drives HookRelay through its real HTTP API and measures it
// from the outside, for bench/results. It never estimates: every number comes
// from timed HTTP calls or from rows in Postgres.
//
//	loadgen setup  -api URL -keys K1,K2 -receiver URL -endpoints N
//	loadgen run    -api URL -keys K -dsn DSN -rate R -concurrency C -warmup 5s -duration 30s [-wait 2m] [-kill-pid P -kill-worker-id W -kill-after 15s]
//	loadgen drain  -dsn DSN -warmup 5s -duration 30s
//	loadgen report results/*.json
//
// run and drain print one JSON result (or markdown with -format markdown);
// report renders a directory of JSON results as markdown tables.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "loadgen:", err)
		os.Exit(1)
	}
}

const usage = "usage: loadgen setup|run|drain|report [flags] (loadgen <command> -h for flags)"

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "setup":
		return cmdSetup(ctx, args[1:])
	case "run":
		return cmdRun(ctx, args[1:], out)
	case "drain":
		return cmdDrain(ctx, args[1:], out)
	case "report":
		return cmdReport(args[1:], out)
	default:
		return fmt.Errorf("unknown command %q\n%s", args[0], usage)
	}
}

// metaFlags collects repeated -meta key=value settings recorded in the result.
type metaFlags map[string]string

func (m metaFlags) String() string { return fmt.Sprint(map[string]string(m)) }

func (m metaFlags) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("want key=value, got %q", v)
	}
	m[k] = val
	return nil
}

type common struct {
	format, out string
	meta        metaFlags
	scenario    string
}

func (c *common) register(fs *flag.FlagSet) {
	c.meta = metaFlags{}
	fs.StringVar(&c.scenario, "scenario", "", "scenario name recorded in the result")
	fs.StringVar(&c.format, "format", "json", "output format: json|markdown")
	fs.StringVar(&c.out, "out", "", "write the result to this file instead of stdout")
	fs.Var(c.meta, "meta", "key=value recorded in the result (repeatable)")
}

func (c *common) emit(r Result, stdout io.Writer) error {
	r.Scenario, r.Meta = c.scenario, c.meta
	var b []byte
	switch c.format {
	case "json":
		var err error
		if b, err = json.MarshalIndent(r, "", "  "); err != nil {
			return err
		}
		b = append(b, '\n')
	case "markdown":
		b = []byte(renderMarkdown([]Result{r}))
	default:
		return fmt.Errorf("-format must be json or markdown, got %q", c.format)
	}
	if c.out == "" {
		_, err := stdout.Write(b)
		return err
	}
	return os.WriteFile(c.out, b, 0o600)
}

func newClient(concurrency int) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = concurrency * 2
	tr.MaxIdleConnsPerHost = concurrency * 2
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}

func splitKeys(s string) ([]string, error) {
	var keys []string
	for k := range strings.SplitSeq(s, ",") {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("-keys needs at least one tenant API key")
	}
	return keys, nil
}

func cmdSetup(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	api := fs.String("api", "http://127.0.0.1:8080", "relay API base URL")
	keys := fs.String("keys", os.Getenv("LOADGEN_KEYS"), "comma-separated tenant API keys (default $LOADGEN_KEYS)")
	receiver := fs.String("receiver", "http://127.0.0.1:9090", "fakereceiver base URL (signing secrets are registered here)")
	endpoints := fs.Int("endpoints", 1, "endpoints to create per tenant, all pointing at the receiver")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenantKeys, err := splitKeys(*keys)
	if err != nil {
		return err
	}
	if *endpoints < 1 {
		return errors.New("-endpoints must be >= 1")
	}
	client := newClient(1)
	for _, key := range tenantKeys {
		for i := range *endpoints {
			secret, err := createEndpoint(ctx, client, *api, key, fmt.Sprintf("%s/hook/%d", *receiver, i))
			if err != nil {
				return err
			}
			if err := trustSecret(ctx, client, *receiver, secret); err != nil {
				return err
			}
		}
	}
	return nil
}

var runIDPattern = regexp.MustCompile(`^[a-zA-Z0-9._]{1,64}$`)

func cmdRun(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var c common
	c.register(fs)
	api := fs.String("api", "http://127.0.0.1:8080", "relay API base URL")
	keys := fs.String("keys", os.Getenv("LOADGEN_KEYS"), "comma-separated tenant API keys (default $LOADGEN_KEYS)")
	dsn := fs.String("dsn", os.Getenv("LOADGEN_DSN"), "Postgres DSN for delivery measurements; empty skips them (default $LOADGEN_DSN)")
	runID := fs.String("run", "", "run id used as the Idempotency-Key prefix (default random)")
	rate := fs.Float64("rate", 0, "messages per second; 0 = closed loop at -concurrency")
	concurrency := fs.Int("concurrency", 32, "concurrent HTTP requests")
	warmup := fs.Duration("warmup", 5*time.Second, "load before the measured window (excluded from statistics)")
	duration := fs.Duration("duration", 30*time.Second, "measured window")
	payloadBytes := fs.Int("payload-bytes", 256, "padding bytes in each message payload")
	wait := fs.Duration("wait", 2*time.Minute, "after the load, wait this long for deliveries to finish (needs -dsn; 0 = do not wait)")
	killPID := fs.Int("kill-pid", 0, "chaos: SIGKILL this worker process during the load")
	killWorkerID := fs.String("kill-worker-id", "", "chaos: RELAY_WORKER_ID of -kill-pid")
	killAfter := fs.Duration("kill-after", 15*time.Second, "chaos: kill this long after the load starts")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tenantKeys, err := splitKeys(*keys)
	if err != nil {
		return err
	}
	if *runID == "" {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		*runID = "r" + hex.EncodeToString(b)
	}
	switch {
	case !runIDPattern.MatchString(*runID):
		return errors.New("-run must match " + runIDPattern.String())
	case *concurrency < 1 || *rate < 0 || *duration <= 0 || *warmup < 0:
		return errors.New("need -concurrency >= 1, -rate >= 0, -duration > 0, -warmup >= 0")
	case *killPID != 0 && (*dsn == "" || *killWorkerID == ""):
		return errors.New("-kill-pid needs -dsn and -kill-worker-id")
	}

	var pool *pgxpool.Pool
	if *dsn != "" {
		if pool, err = pgxpool.New(ctx, *dsn); err != nil {
			return fmt.Errorf("connect: %w", err)
		}
		defer pool.Close()
	}

	result := Result{Started: time.Now()}
	type killOutcome struct {
		at   time.Time
		held []string
		err  error
	}
	var kill chan killOutcome
	if *killPID != 0 {
		kill = make(chan killOutcome, 1)
		go func() {
			at, held, err := killWorker(ctx, pool, *killPID, *killWorkerID, *killAfter)
			kill <- killOutcome{at, held, err}
		}()
	}

	lo := runLoad(ctx, loadConfig{
		API: strings.TrimRight(*api, "/"), Keys: tenantKeys, Run: *runID, Rate: *rate, Concurrency: *concurrency,
		Warmup: *warmup, Duration: *duration, PayloadBytes: *payloadBytes,
	}, newClient(*concurrency))
	result.Submit = &lo.stats
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if lo.stats.Rate > 0 && lo.stats.PerSecond < 0.95*lo.stats.Rate {
		result.Warnings = append(result.Warnings, fmt.Sprintf("accepted %.1f msg/s, below the %.0f msg/s target", lo.stats.PerSecond, lo.stats.Rate))
	}

	if pool != nil && *wait > 0 {
		waited, err := awaitDeliveries(ctx, pool, *runID, *wait)
		if err != nil {
			return err
		}
		ds, err := deliveryStats(ctx, pool, *runID, lo.windowStart, lo.windowEnd)
		if err != nil {
			return err
		}
		ds.WaitedFor = waited.Seconds()
		result.Delivery = &ds
		if ds.Unfinished > 0 {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%d measured deliveries unfinished after waiting %s; end-to-end percentiles exclude them", ds.Unfinished, *wait))
		}
	}
	if kill != nil {
		k := <-kill
		if k.err != nil {
			return k.err
		}
		cs, err := chaosStats(ctx, pool, *runID, *killWorkerID, k.at, *killAfter, k.held)
		if err != nil {
			return err
		}
		result.Chaos = &cs
	}
	if pool != nil {
		if result.Tables, err = tableStats(ctx, pool); err != nil {
			return err
		}
	}
	result.Finished = time.Now()
	return c.emit(result, stdout)
}

func cmdDrain(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("drain", flag.ContinueOnError)
	var c common
	c.register(fs)
	dsn := fs.String("dsn", os.Getenv("LOADGEN_DSN"), "Postgres DSN of the database being drained (default $LOADGEN_DSN)")
	warmup := fs.Duration("warmup", 5*time.Second, "time after the call before the window starts")
	duration := fs.Duration("duration", 30*time.Second, "measured window")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" || *duration <= 0 {
		return errors.New("drain needs -dsn and -duration > 0")
	}
	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer pool.Close()
	result := Result{Started: time.Now()}
	d, err := measureDrain(ctx, pool, *warmup, *duration)
	if err != nil {
		return err
	}
	result.Drain = &d
	if d.BacklogDrained {
		result.Warnings = append(result.Warnings, "backlog ran out inside the window: the rate is a lower bound")
	}
	if result.Tables, err = tableStats(ctx, pool); err != nil {
		return err
	}
	result.Finished = time.Now()
	return c.emit(result, stdout)
}

func cmdReport(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("report needs one or more result JSON files")
	}
	results := make([]Result, 0, len(args))
	for _, path := range args {
		raw, err := os.ReadFile(path) //nolint:gosec // paths are the operator's own result files
		if err != nil {
			return err
		}
		var r Result
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		results = append(results, r)
	}
	_, err := io.WriteString(stdout, renderMarkdown(results))
	return err
}
