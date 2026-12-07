package scraper

import (
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

const defaultPortalBase = "https://portal.ewubd.edu"

type cacheEntry[T any] struct {
	value     T
	expiresAt time.Time
}

type flightCall[T any] struct {
	wg  sync.WaitGroup
	val T
	err error
}

// Client holds a persistent HTTP session, tuned connection pool, and short-lived caches for the EWU portal.
type Client struct {
	http       *http.Client
	baseURL      string
	credProvider func() (string, string)
	loginMu      sync.Mutex
	loggedIn   bool
	sessionGen uint64

	cacheMu     sync.RWMutex
	deptCache   cacheEntry[[]Department]
	semCache    cacheEntry[[]Semester]
	deptCourse  map[string]cacheEntry[[]Course]
	semCourses  map[int]cacheEntry[[]Course]

	flightMu      sync.Mutex
	deptFlight    *flightCall[[]Department]
	semFlight     *flightCall[[]Semester]
	offeredFlight map[string]*flightCall[[]Course]
	allSemFlight  map[int]*flightCall[[]Course]
}

func (c *Client) GetHTTP() *http.Client {
	return c.http
}

// NewClient creates a new scraper client with a persistent cookie jar and tuned HTTP/2+keep-alive pool.
func NewClient() *Client {
	return NewClientWithBaseURL(defaultPortalBase)
}

// NewClientWithBaseURL creates a scraper client targeting a specific base URL (useful for testing).
func NewClientWithBaseURL(baseURL string) *Client {
	jar, _ := cookiejar.New(&cookiejar.Options{
		PublicSuffixList: publicsuffix.List,
	})
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Client{
		http: &http.Client{
			Jar:       jar,
			Transport: transport,
			Timeout:   25 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return nil
			},
		},
		baseURL:       strings.TrimRight(baseURL, "/"),
		deptCourse:    make(map[string]cacheEntry[[]Course]),
		semCourses:    make(map[int]cacheEntry[[]Course]),
		offeredFlight: make(map[string]*flightCall[[]Course]),
		allSemFlight:  make(map[int]*flightCall[[]Course]),
	}
}

// SetCredentialsProvider configures a dynamic credential lookup callback (e.g. from store).
func (c *Client) SetCredentialsProvider(fn func() (username, password string)) {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.credProvider = fn
}

// InvalidateCaches clears cached portal responses (used when forcing a fresh portal read).
func (c *Client) InvalidateCaches() {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	c.deptCache = cacheEntry[[]Department]{}
	c.semCache = cacheEntry[[]Semester]{}
	clear(c.deptCourse)
	clear(c.semCourses)
}

// doRequest performs an authenticated GET request with browser-like headers.
func (c *Client) doRequest(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	req.Header.Set("Referer", c.baseURL+"/Home/OfferedCoursesStudent")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	return resp, nil
}
