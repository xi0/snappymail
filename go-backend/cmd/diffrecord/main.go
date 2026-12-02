// Command diffrecord records the differential fixtures of SPEC.md Step 33.
//
// It starts the Go backend (built from this module) and, when a PHP backend is
// reachable or requested, the PHP backend as well, replays the Step 33 request
// set against both and stores the normalised responses in
// testdata/step33/fixtures.json where `make diff-test` compares them.
//
// Usage (from go-backend/):
//
//	make diff-record                     # Go golden only (deterministic)
//	make diff-record-php                 # also start php -S
//	make diff-record-php PHP_URL=…       # also use an already running PHP
//	go run ./cmd/diffrecord -php http://127.0.0.1:8888
//
// Without a reachable PHP backend the Go responses are recorded and diff-test
// falls back to a regression check against them.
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
	noPHP := flags.Bool("no-php", false, "do not try to start php -S")

	if err := flags.Parse(args); nil != err {
		return err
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

	tempData, err := os.MkdirTemp("", "snappymail-diff-data-*")
	if nil != err {
		return fmt.Errorf("create data folder: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(tempData)
	}()

	// The Go backend runs against a deterministic install tree; the built
	// frontend bundles are not part of the repository (see install.go).
	treeRoot, cleanupTree, err := diffharness.PrepareInstallTree(rootPath)
	if nil != err {
		return err
	}
	defer cleanupTree()

	goBackend, err := startBackend(*goURL, func() (*diffharness.Server, error) {
		return diffharness.StartGo(moduleRoot, treeRoot, tempData)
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

	phpBackend, phpErr := startBackend(*phpURL, func() (*diffharness.Server, error) {
		if *noPHP {
			return nil, fmt.Errorf("disabled with -no-php")
		}
		return diffharness.StartPHP(rootPath)
	})
	if nil != phpErr && "" == *phpURL && !*noPHP {
		fmt.Fprintf(os.Stderr,
			"warning: no PHP backend (%v), recording the Go responses only\n", phpErr)
	}
	if nil != phpBackend {
		defer phpBackend.Stop()
	}

	phpResponses := map[string]diffharness.Response{}
	phpBaseURL := ""
	if nil != phpBackend && "" != phpBackend.URL {
		subset := make([]diffharness.Case, 0, len(cases))
		for _, test := range cases {
			if !test.AssetDependent {
				subset = append(subset, test)
			}
		}

		responses, replayErr := diffharness.Replay(phpBackend.URL, subset)
		if nil != replayErr {
			// A PHP backend without the rewritten query string (no .htaccess
			// under php -S) cannot answer the service paths; keep the Go side.
			fmt.Fprintf(os.Stderr,
				"warning: PHP backend replay failed (%v), recording the Go responses only\n",
				replayErr)
		} else if !usablePHPRecording(responses) {
			// A PHP backend that cannot reach its data folder answers errors for
			// every request; such a recording must not become the expectation.
			fmt.Fprintln(os.Stderr,
				"warning: the PHP backend did not answer every request successfully, "+
					"recording the Go responses only")
		} else {
			phpBaseURL = phpBackend.URL
			for index, test := range subset {
				phpResponses[test.Name] = responses[index]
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

	if err := diffharness.SaveFixture(outPath, fixture); nil != err {
		return fmt.Errorf("save fixture: %w", err)
	}

	fmt.Printf("recorded %d cases in %s (php: %s)\n", len(fixture.Cases), outPath,
		phpBaseURLOrNone(phpBaseURL))

	return nil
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

// usablePHPRecording reports whether the PHP backend answered every request
// with a 2xx status. A backend that cannot reach its data folder answers errors
// for every request; such a recording must not become the Go expectation.
func usablePHPRecording(responses []diffharness.Response) bool {
	if 0 == len(responses) {
		return false
	}

	for _, response := range responses {
		if 200 > response.Status || 299 < response.Status {
			return false
		}
	}

	return true
}
