package diffharness

// Replay sends the request set to one backend and returns the normalised
// responses in the order of the cases.
//
// Revision R4 replaced the original "one shared client, one request each"
// replay with the state the frontend keeps:
//
//   - every measured case gets its own cookie jar, so an authenticated group
//     does not turn the guest cases that follow it into logged-in requests;
//   - Case.Setup is replayed on that jar first (AppData → Login), which is how
//     the frontend enters the webmail;
//   - Case.ConnectToken remembers the connection token of a setup step and
//     Case.Capture remembers an arbitrary JSON value, both usable as
//     "{{name}}" placeholders in a later Target/Body/Header — the way app.js
//     echoes AppData's System.token as the X-SM-Token header and hands a RawKey
//     back;
//   - Case.Multipart sends the "uploader" body of ?/Upload and friends.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"strings"
	"time"
)

// connectionTokenHeader is the request header app.js sends AppData's
// System.token in (static/js/boot.js: `init.headers['X-SM-Token'] = XToken`),
// which ServiceJson() validates (PHP: $_SERVER['HTTP_X_SM_TOKEN']).
//
// SPEC.md R4 spells it "X-SMTP-Token"; the header is not transport specific and
// both backends read HTTP_X_SM_TOKEN, so the harness uses the real name. A case
// that sets the header itself keeps its value.
const connectionTokenHeader = "X-SM-Token"

// replayClient is the client Replay uses: no redirects are followed (the
// Location header itself is compared) and the cookies of one measured case are
// kept in the jar attached by newReplaySession().
func replayClient(jar http.CookieJar) *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		Jar:     jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// replaySession is the state of one measured case: the cookies, the connection
// token and the captured JSON values.
type replaySession struct {
	client   *http.Client
	token    string
	captures map[string]string
}

// newReplaySession builds an empty session with its own cookie jar.
func newReplaySession() (*replaySession, error) {
	jar, err := cookiejar.New(nil)
	if nil != err {
		return nil, fmt.Errorf("create cookie jar: %w", err)
	}
	return &replaySession{client: replayClient(jar), captures: map[string]string{}}, nil
}

// Replay runs every case against baseURL.
func Replay(baseURL string, cases []Case) ([]Response, error) {
	responses := make([]Response, 0, len(cases))

	for _, test := range cases {
		session, err := newReplaySession()
		if nil != err {
			return nil, fmt.Errorf("%s: %w", test.Name, err)
		}

		for _, setup := range test.Setup {
			if _, err := replayOne(session, baseURL, setup); nil != err {
				return nil, fmt.Errorf("%s: setup %s: %w", test.Name, setup.Name, err)
			}
		}

		response, err := replayOne(session, baseURL, test)
		if nil != err {
			return nil, fmt.Errorf("%s: %w", test.Name, err)
		}

		responses = append(responses, response)
	}

	return responses, nil
}

// replayOne sends one case on the session and normalises the answer.
func replayOne(session *replaySession, baseURL string, test Case) (Response, error) {
	method := test.Method
	if "" == method {
		method = http.MethodGet
	}

	body, contentType := requestBody(session, test)
	target := session.expand(test.Target)

	request, err := http.NewRequest(method, baseURL+target, body)
	if nil != err {
		return Response{}, err
	}
	request.Header.Set("User-Agent", "snappymail-diffharness/1")
	for name, value := range test.Headers {
		request.Header.Set(name, session.expand(value))
	}
	if "" != contentType && "" == request.Header.Get("Content-Type") {
		request.Header.Set("Content-Type", contentType)
	} else if "" != test.Body && "" == request.Header.Get("Content-Type") {
		request.Header.Set("Content-Type", "application/json")
	}
	// app.js sends AppData's System.token as the X-SM-Token header on every
	// request; the dispatcher then validates it and skips the XToken body check.
	if "" != session.token && "" == request.Header.Get(connectionTokenHeader) {
		request.Header.Set(connectionTokenHeader, session.token)
	}

	response, err := session.client.Do(request)
	if nil != err {
		return Response{}, err
	}
	defer func() {
		_ = response.Body.Close()
	}()

	content, err := io.ReadAll(response.Body)
	if nil != err {
		return Response{}, err
	}

	session.capture(test, content)

	return Normalize(response.StatusCode, response.Header, content), nil
}

// requestBody builds the request body of a case: the raw Body, a
// multipart/form-data document when Multipart is set, or nothing.
func requestBody(session *replaySession, test Case) (io.Reader, string) {
	if 0 < len(test.Multipart) {
		buffer := &bytes.Buffer{}
		writer := multipart.NewWriter(buffer)

		// Go maps have no order, so the fields are written in a fixed order to
		// keep the recording reproducible.
		names := make([]string, 0, len(test.Multipart))
		for name := range test.Multipart {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			_ = writer.WriteField(name, session.expand(test.Multipart[name]))
		}
		_ = writer.Close()

		return buffer, writer.FormDataContentType()
	}

	if "" == test.Body {
		return nil, ""
	}
	return strings.NewReader(session.expand(test.Body)), ""
}

// capture stores the connection token and the Capture value of a response.
func (s *replaySession) capture(test Case, body []byte) {
	if "" == test.Capture && !test.ConnectToken {
		return
	}

	var document any
	if err := json.Unmarshal(body, &document); nil != err {
		return
	}

	if test.ConnectToken {
		for _, path := range []string{"System.token", "Result.System.token"} {
			if value, ok := lookupJSONPath(document, path); ok {
				s.token = value
				s.captures["token"] = value
				break
			}
		}
	}

	if "" != test.Capture {
		if value, ok := lookupJSONPath(document, test.Capture); ok {
			s.captures[test.Capture] = value
			// The short name (the last path element) is an alias, so a case can
			// write {{fileHash}} instead of {{Result.fileHash}}.
			if index := strings.LastIndexByte(test.Capture, '.'); 0 <= index {
				s.captures[test.Capture[index+1:]] = value
			}
		}
	}
}

// expand replaces the {{name}} placeholders of a target, body or header with the
// values a setup step captured.
func (s *replaySession) expand(value string) string {
	if !strings.Contains(value, "{{") {
		return value
	}
	for name, replacement := range s.captures {
		value = strings.ReplaceAll(value, "{{"+name+"}}", replacement)
	}
	return value
}

// lookupJSONPath walks a dotted path through decoded JSON documents.
func lookupJSONPath(document any, path string) (string, bool) {
	current := document

	for _, element := range strings.Split(path, ".") {
		object, ok := current.(map[string]any)
		if !ok {
			return "", false
		}
		if current, ok = object[element]; !ok {
			return "", false
		}
	}

	value, ok := current.(string)
	return value, ok
}
