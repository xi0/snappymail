package diffharness

// Replay sends the request set to one backend and returns the normalised
// responses in the order of the cases.

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// replayClient is the client Replay uses: no redirects are followed (the
// Location header itself is compared) and no client side cache interferes.
func replayClient() *http.Client {
	return &http.Client{
		Timeout: 60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Replay runs every case against baseURL.
func Replay(baseURL string, cases []Case) ([]Response, error) {
	client := replayClient()

	responses := make([]Response, 0, len(cases))
	for _, test := range cases {
		response, err := replayOne(client, baseURL, test)
		if nil != err {
			return nil, fmt.Errorf("%s: %w", test.Name, err)
		}
		responses = append(responses, response)
	}

	return responses, nil
}

// replayOne sends one case and normalises the answer.
func replayOne(client *http.Client, baseURL string, test Case) (Response, error) {
	method := test.Method
	if "" == method {
		method = http.MethodGet
	}

	request, err := http.NewRequest(method, baseURL+test.Target, strings.NewReader(test.Body))
	if nil != err {
		return Response{}, err
	}
	request.Header.Set("User-Agent", "snappymail-diffharness/1")
	for name, value := range test.Headers {
		request.Header.Set(name, value)
	}
	if "" != test.Body && "" == request.Header.Get("Content-Type") {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := client.Do(request)
	if nil != err {
		return Response{}, err
	}
	defer func() {
		_ = response.Body.Close()
	}()

	body, err := io.ReadAll(response.Body)
	if nil != err {
		return Response{}, err
	}

	return Normalize(response.StatusCode, response.Header, body), nil
}
