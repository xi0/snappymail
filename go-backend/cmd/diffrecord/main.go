// Command diffrecord records the differential fixtures of SPEC.md Step 33.
//
// It prepares the install tree and the data folder (see diffharness), starts the
// Go backend (built from this module) and, when a PHP backend is reachable or
// requested, the PHP backend as well, replays the Step 33 request set against
// both and stores the normalised responses in testdata/step33/fixtures.json
// where `make diff-test` compares them.
//
// Usage (from go-backend/):
//
//	make diff-record                     # Go golden only (offline, deterministic)
//	make diff-record-php                 # start php -S and record the PHP column
//	make diff-record-php PHP_URL=…       # use an already running PHP backend
//	go run ./cmd/diffrecord -require-php # fail when PHP cannot be recorded
//
// Revision R4 made the PHP side mandatory for CI: `-php` (and PHP_URL) now fail
// the run when the recording is unusable instead of warning, `-require-php`
// does the same for an implicitly started PHP backend, and both backends replay
// against copies of the *prepared* data folder. `-no-php` remains the explicit
// offline opt-in of `make diff-record`.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/xi0/snappymail/go-backend/internal/diffharness"
)

// defaultFixture is the recorded fixture relative to the module root.
const defaultFixture = "testdata/step33/fixtures.json"

func main() {
	if err := run(os.Args[1:]); nil != err {
		fmt.Fprintln(os.Stderr, "diff-record:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("diffrecord", flag.ContinueOnError)

	root := flags.String("root", "", "install tree root (defaults to the repository root)")
	out := flags.String("out", defaultFixture, "fixture file, relative to the module root")
	phpURL := flags.String("php", "", "already running PHP backend URL")
	goURL := flags.String("go", "", "already running Go backend URL")
	noPHP := flags.Bool("no-php", false, "record the Go responses only (offline)")
	requirePHP := flags.Bool("require-php", false, "fail unless the PHP column is recorded")
	imap := flags.String("imap", "",
		"IMAP endpoint (host:port) of the test domain, SNAPPYMAIL_DIFF_IMAP")
	smtp := flags.String("smtp", "",
		"SMTP endpoint (host:port) of the test domain, SNAPPYMAIL_DIFF_SMTP")
	sieve := flags.String("sieve", "",
		"ManageSieve endpoint (host:port) of the test domain, SNAPPYMAIL_DIFF_SIEVE")
	caldav := flags.String("caldav", "",
		"CalDAV base URL of the test domain's plugin, SNAPPYMAIL_DIFF_CALDAV")

	if err := flags.Parse(args); nil != err {
		return err
	}

	if *noPHP && *requirePHP {
		return fmt.Errorf("-no-php and -require-php are mutually exclusive")
	}

	moduleRoot, err := diffharness.ModuleRoot()
	if nil != err {
		return err
	}

	rootPath := *root
	if "" == rootPath {
		rootPath = filepath.Dir(moduleRoot)
	}
	if rootPath, err = filepath.Abs(rootPath); nil != err {
		return fmt.Errorf("resolve install tree: %w", err)
	}

	outPath := *out
	if !filepath.IsAbs(outPath) {
		outPath = filepath.Join(moduleRoot, filepath.FromSlash(outPath))
	}

	endpoints := diffharness.Endpoints{
		IMAP:   endpoint(*imap, "SNAPPYMAIL_DIFF_IMAP"),
		SMTP:   endpoint(*smtp, "SNAPPYMAIL_DIFF_SMTP"),
		Sieve:  endpoint(*sieve, "SNAPPYMAIL_DIFF_SIEVE"),
		CalDAV: endpoint(*caldav, "SNAPPYMAIL_DIFF_CALDAV"),
	}

	// The Go backend runs against a deterministic install tree; the built
	// frontend bundles are not part of the repository (see install.go).
	treeRoot, cleanupTree, err := diffharness.PrepareInstallTree(rootPath)
	if nil != err {
		return err
	}
	defer cleanupTree()

	// One prepared data folder per backend: the requests write storage, cache,
	// logs and (on login) the account folders, and the two backends must not
	// interfere with each other.
	goData, err := prepareData("snappymail-diff-data-go-*", rootPath, endpoints)
	if nil != err {
		return err
	}
	defer func() {
		_ = os.RemoveAll(goData)
	}()

	goBackend, err := startBackend(*goURL, func() (*diffharness.Server, error) {
		return diffharness.StartGo(moduleRoot, treeRoot, goData)
	})
	if nil != err {
		return fmt.Errorf("go backend: %w", err)
	}
	defer goBackend.Stop()

	cases := diffharness.Step33Cases()

	goResponses, err := diffharness.Replay(goBackend.URL, cases)
	if nil != err {
		return fmt.Errorf("replay go backend: %w", err)
	}

	phpResponses := map[string]diffharness.Response{}
	phpBaseURL := ""

	if !*noPHP {
		phpBackend, phpErr := startPHP(*phpURL, rootPath, endpoints)
		if nil != phpErr {
			if "" != *phpURL || *requirePHP {
				// An explicit URL or -require-php must not silently degrade.
				return fmt.Errorf("PHP backend: %w", phpErr)
			}
			fmt.Fprintf(os.Stderr,
				"warning: no PHP backend (%v), recording the Go responses only\n", phpErr)
		} else {
			defer phpBackend.Stop()

			subset := make([]diffharness.Case, 0, len(cases))
			for _, test := range cases {
				// PHPExempt cases need a live mailbox/session the harness does
				// not provide yet (see cases.go), so their PHP column is skipped.
				if !test.AssetDependent && !test.PHPExempt {
					subset = append(subset, test)
				}
			}

			responses, replayErr := diffharness.Replay(phpBackend.URL, subset)
			switch {
			case nil != replayErr:
				if *requirePHP {
					return fmt.Errorf("replay php backend: %w", replayErr)
				}
				fmt.Fprintf(os.Stderr,
					"warning: PHP backend replay failed (%v), recording the Go responses only\n",
					replayErr)
			case !usablePHPRecording(responses):
				// A backend that cannot reach its data folder answers errors for
				// every request; such a recording must not become the expectation.
				if *requirePHP {
					return fmt.Errorf("the PHP backend did not answer every request successfully")
				}
				fmt.Fprintln(os.Stderr,
					"warning: the PHP backend did not answer every request successfully, "+
						"recording the Go responses only")
			default:
				phpBaseURL = phpBackend.URL
				for index, test := range subset {
					phpResponses[test.Name] = responses[index]
				}
			}
		}
	}

	fixture := &diffharness.Fixture{
		GeneratedBy: "make diff-record",
		PHPBaseURL:  phpBaseURL,
		Cases:       make([]diffharness.Record, 0, len(cases)),
	}

	for index, test := range cases {
		var phpResponse *diffharness.Response
		if recorded, ok := phpResponses[test.Name]; ok {
			response := recorded
			phpResponse = &response
		}
		fixture.Cases = append(fixture.Cases,
			diffharness.RecordCase(test, phpResponse, goResponses[index]))
	}

	if problems := diffharness.CoverageProblems(fixture, cases, "" != phpBaseURL); 0 < len(problems) {
		for _, problem := range problems {
			fmt.Fprintln(os.Stderr, "coverage:", problem)
		}
		if *requirePHP || !*noPHP {
			return fmt.Errorf("the recording does not cover the request set")
		}
	}

	if err := diffharness.SaveFixture(outPath, fixture); nil != err {
		return fmt.Errorf("save fixture: %w", err)
	}

	fmt.Printf("recorded %d cases in %s (php: %s, endpoints: %s)\n", len(fixture.Cases), outPath,
		phpBaseURLOrNone(phpBaseURL), endpointsOrNone(endpoints))

	return nil
}

// endpoint returns the flag value or the environment fallback.
func endpoint(value, environment string) string {
	if "" != value {
		return value
	}
	return os.Getenv(environment)
}

// prepareData writes a prepared data folder in a fresh temp directory.
func prepareData(pattern, repoRoot string, endpoints diffharness.Endpoints) (string, error) {
	dir, err := os.MkdirTemp("", pattern)
	if nil != err {
		return "", fmt.Errorf("create data folder: %w", err)
	}

	if err := diffharness.WriteDataTree(dir, diffharness.DataOptions{
		RepoRoot:  repoRoot,
		Endpoints: endpoints,
	}); nil != err {
		_ = os.RemoveAll(dir)
		return "", err
	}

	return dir, nil
}

// startPHP returns the already running backend at url, else starts a prepared
// `php -S` tree on its own copy of the data folder.
func startPHP(url, repoRoot string, endpoints diffharness.Endpoints) (*diffharness.Server, error) {
	if "" != url {
		return &diffharness.Server{URL: url}, nil
	}

	data, err := prepareData("snappymail-diff-data-php-*", repoRoot, endpoints)
	if nil != err {
		return nil, err
	}

	tree, cleanupTree, err := diffharness.PreparePHPInstallTree(repoRoot, data)
	if nil != err {
		_ = os.RemoveAll(data)
		return nil, err
	}

	server, err := diffharness.StartPHP(tree)
	if nil != err {
		cleanupTree()
		_ = os.RemoveAll(data)
		return nil, err
	}

	// Both temp folders go away when the backend stops.
	server.Adopt(func() {
		cleanupTree()
		_ = os.RemoveAll(data)
	})

	return server, nil
}

// startBackend returns the already running backend at url, or starts one.
func startBackend(url string, start func() (*diffharness.Server, error)) (*diffharness.Server, error) {
	if "" != url {
		return &diffharness.Server{URL: url}, nil
	}
	return start()
}

// phpBaseURLOrNone labels the PHP column of the summary line.
func phpBaseURLOrNone(url string) string {
	if "" == url {
		return "not recorded"
	}
	return url
}

// endpointsOrNone labels the mock endpoints of the summary line.
func endpointsOrNone(endpoints diffharness.Endpoints) string {
	if endpoints.Empty() {
		return "none (closed ports)"
	}
	return fmt.Sprintf("imap=%s smtp=%s sieve=%s caldav=%s",
		endpoints.IMAP, endpoints.SMTP, endpoints.Sieve, endpoints.CalDAV)
}

// usablePHPRecording reports whether the PHP backend answered every request with
// a real answer. A backend that cannot reach its data folder fails every request
// with a server error; such a recording must not become the Go expectation.
//
// Redirects and client errors are legitimate answers of the request set
// (ServiceMailto/ServiceSso redirect with 302, ServiceProxyExternal answers 404),
// so only a 5xx disqualifies the recording.
func usablePHPRecording(responses []diffharness.Response) bool {
	if 0 == len(responses) {
		return false
	}

	for _, response := range responses {
		if 500 <= response.Status {
			return false
		}
	}

	return true
}
