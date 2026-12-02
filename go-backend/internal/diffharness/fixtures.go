package diffharness

// Loading and saving the testdata/<step>/fixtures.json document.

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// LoadFixture reads a fixture document.
func LoadFixture(path string) (*Fixture, error) {
	content, err := os.ReadFile(path)
	if nil != err {
		return nil, err
	}

	var fixture Fixture
	if err := json.Unmarshal(content, &fixture); nil != err {
		return nil, err
	}

	return &fixture, nil
}

// SaveFixture writes a fixture document (pretty printed, deterministic key
// order is not required because Go sorts map keys).
func SaveFixture(path string, fixture *Fixture) error {
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if nil != err {
		return err
	}
	encoded = append(encoded, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o755); nil != err {
		return err
	}

	return os.WriteFile(path, encoded, 0o644)
}

// RecordCase pairs the responses of one case with its request.
func RecordCase(test Case, php *Response, goResponse Response) Record {
	return Record{Case: test, PHP: php, Go: &goResponse}
}
