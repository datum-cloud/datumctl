// Package orgsetup creates organizations for the signed-in user and records
// what they agreed to, the way the cloud portal's onboarding does, so a person
// or an agent can set up an organization from the terminal.
package orgsetup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"golang.org/x/oauth2"

	"go.datum.net/datumctl/internal/miloapi"
	"go.datum.net/datumctl/internal/version"
)

// API makes JSON requests to Milo as the signed-in user.
type API struct {
	// Server is the API server's base URL, such as https://api.datum.net.
	Server string
	// UserID is the signed-in user's ID (the token's subject).
	UserID string
	HTTP   *http.Client
}

// NewAPI returns an API that authenticates with tokenSource.
func NewAPI(apiHostname, userID string, tokenSource oauth2.TokenSource) *API {
	server := apiHostname
	if !strings.HasPrefix(server, "http://") && !strings.HasPrefix(server, "https://") {
		server = "https://" + server
	}
	return &API{
		Server: strings.TrimRight(server, "/"),
		UserID: userID,
		HTTP: &http.Client{Transport: &oauth2.Transport{
			Source: tokenSource,
			Base:   http.DefaultTransport,
		}},
	}
}

// userPath returns path on the signed-in user's control plane.
func (a *API) userPath(path string) string {
	return miloapi.UserControlPlaneURL(a.Server, a.UserID) + path
}

// StatusError is a non-2xx response.
type StatusError struct {
	Method     string
	URL        string
	StatusCode int
	Body       string
}

func (e *StatusError) Error() string {
	msg := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.URL, e.StatusCode)
	if e.Body != "" {
		msg += ": " + e.Body
	}
	return msg
}

// apiMessage returns the message field of a Kubernetes Status body, or the
// raw body.
func (e *StatusError) apiMessage() string {
	var status struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(e.Body), &status) == nil && status.Message != "" {
		return status.Message
	}
	return e.Body
}

// IsStatus reports whether err is a StatusError with one of codes.
func IsStatus(err error, codes ...int) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	for _, c := range codes {
		if se.StatusCode == c {
			return true
		}
	}
	return false
}

// do sends body (marshalled to JSON unless nil) and decodes the response into
// out (unless nil).
func (a *API) do(ctx context.Context, method, url, contentType string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", version.UserAgent())
	if body != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &StatusError{Method: method, URL: url, StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
