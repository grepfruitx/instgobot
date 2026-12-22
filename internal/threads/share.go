package threads

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const (
	shareTimeout   = 10 * time.Second
	shareUserAgent = "Go-http-client/1.1"
)

var (
	shareLinkRe = regexp.MustCompile(`threads\.com/share/([A-Za-z0-9_-]+)`)
	postPathRe  = regexp.MustCompile(`^/@[^/]+/post/[^/]+`)

	shareBaseURL = "https://www.threads.com/share/"

	shareClient = &http.Client{
		Timeout: shareTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

func resolveShareLink(ctx context.Context, rawURL string) (string, error) {
	m := shareLinkRe.FindStringSubmatch(rawURL)
	if m == nil {
		return rawURL, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, shareBaseURL+m[1], nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", shareUserAgent)

	resp, err := shareClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("threads share link: %w", err)
	}
	defer resp.Body.Close()

	target, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		return "", fmt.Errorf("threads share link: %w", err)
	}
	path := postPathRe.FindString(target.Path)
	if path == "" {
		return "", fmt.Errorf("threads share link: no post in redirect, status %d", resp.StatusCode)
	}
	return "https://www.threads.com" + path, nil
}
