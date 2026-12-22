package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/Soroban-CII/soroindex/internal/clierr"
)

func init() {
	commands["health"] = command{
		summary: "check HTTP health of a running sep47idx instance",
		run:     runHealth,
	}
}

func runHealth(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("health", stderr, jsonMode)
	probeURL := fs.String("url", "http://127.0.0.1:8080/v1/health", "health check URL to probe")
	timeout := fs.Duration("timeout", 5*time.Second, "HTTP probe timeout")
	// Read by jsonRequested before parsing; defined so --json is accepted.
	fs.Bool("json", false, "print errors as JSON (env SEP47IDX_JSON); success still prints ok")
	if err := parse(fs, args); err != nil {
		return readExit("health", err, stderr, jsonMode)
	}
	if fs.NArg() != 0 {
		return readExit("health", clierr.Newf("bad_request", "takes no positional arguments"), stderr, jsonMode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *probeURL, nil)
	if err != nil {
		return fail(stderr, jsonMode, "health", clierr.Newf("bad_request", "%v", err))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(stderr, jsonMode, "health", clierr.Newf("unhealthy", "%v", err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fail(stderr, jsonMode, "health", clierr.Newf("unhealthy", "unexpected HTTP status %d", resp.StatusCode))
	}
	_, _ = fmt.Fprintln(stdout, "ok")
	return exitOK
}
