package diffharness

// Coverage validation of a recorded fixture (revision R4).
//
// `make diff-test` compares the Go responses with the recording and, where the
// recording carries a PHP response, with PHP as well. That makes the fixture
// itself the weak point: a case that is not recorded, a record that no longer
// has a case, or a fixture that was recorded without a PHP backend all pass
// silently. CoverageProblems() turns those into failures, and the strict mode
// (`SNAPPYMAIL_DIFF_STRICT=1`, used by `make diff-test-ci`) additionally
// requires the PHP column of every case that is not AssetDependent.

import (
	"fmt"
	"os"
	"sort"
)

// StrictEnv is the environment variable that switches the harness from the
// offline development mode (record missing rows) to the CI mode (require them).
const StrictEnv = "SNAPPYMAIL_DIFF_STRICT"

// FixtureEnv points a comparison run at another recording than the committed
// one. `make test` uses it to compare against a freshly recorded PHP column
// (make diff-test-php) while testdata/step33/fixtures.json keeps being the Go
// regression baseline.
const FixtureEnv = "SNAPPYMAIL_DIFF_FIXTURE"

// Strict reports whether the strict CI mode is enabled.
func Strict() bool {
	value := os.Getenv(StrictEnv)
	return "1" == value || "true" == value
}

// CoverageProblems returns the reasons why fixture does not cover cases.
//
// requirePHP turns a missing PHP response (and a fixture without a PHP base URL)
// into a problem; the offline mode passes false and only checks that every case
// has a Go response.
func CoverageProblems(fixture *Fixture, cases []Case, requirePHP bool) []string {
	var problems []string

	if nil == fixture {
		return []string{"no fixture"}
	}

	recorded := make(map[string]Record, len(fixture.Cases))
	for _, record := range fixture.Cases {
		recorded[record.Case.Name] = record
	}

	expected := make(map[string]bool, len(cases))
	for _, test := range cases {
		expected[test.Name] = true

		record, ok := recorded[test.Name]
		if !ok {
			problems = append(problems, caseLabel(test)+": not recorded")
			continue
		}
		if nil == record.Go {
			problems = append(problems, caseLabel(test)+": no Go response recorded")
		}
		if requirePHP && !test.AssetDependent && !test.PHPExempt && nil == record.PHP {
			problems = append(problems, caseLabel(test)+": no PHP response recorded")
		}
	}

	// A record without a case is a stale expectation: the request set changed
	// and the fixture would keep checking an endpoint nobody asks for.
	stale := make([]string, 0, len(fixture.Cases))
	for _, record := range fixture.Cases {
		if !expected[record.Case.Name] {
			stale = append(stale, record.Case.Name)
		}
	}
	sort.Strings(stale)
	for _, name := range stale {
		problems = append(problems, name+": recorded but no longer in Step33Cases()")
	}

	if requirePHP && "" == fixture.PHPBaseURL {
		problems = append(problems,
			"the fixture was recorded without a PHP backend (phpBaseURL is empty); "+
				"run `make diff-record-php`")
	}

	return problems
}

// caseLabel renders a case for an error message: the group first, so a failure
// names the SPEC step it belongs to.
func caseLabel(test Case) string {
	if "" == test.Group {
		return test.Name
	}
	return fmt.Sprintf("%s: %s", test.Group, test.Name)
}
