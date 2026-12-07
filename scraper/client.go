package scraper

import (
	"net/http"
	"net/http/cookiejar"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

// Client holds a persistent HTTP session for the EWU portal.
type Client struct {
	http     *http.Client
	loginMu  sync.Mutex
	loggedIn bool
}

func (c *Client) GetHTTP() *http.Client {
	return c.http
}

// NewClient creates a new scraper client with a persistent cookie jar.
func NewClient() *Client {
	jar, _ := cookiejar.New(&cookiejar.Options{
		PublicSuffixList: publicsuffix.List,
	})
	return &Client{
		http: &http.Client{
			Jar:     jar,
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				// Follow all redirects
				return nil
			},
		},
		loggedIn: false,
	}
}

// doRequest performs an authenticated GET request, re-logging in if session expired.
func (c *Client) doRequest(req *http.Request) (*http.Response, error) {
	// Always attach the browser-like headers the Angular app uses
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Referer", "https://portal.ewubd.edu/Home/OfferedCoursesStudent")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}
