package scraper

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"ewu-portal/backend/config"
)

const portalBase = "https://portal.ewubd.edu"

// Login performs a full login flow:
//  1. GET the login page to extract the math captcha fields
//  2. Solve the captcha (FirstNo + SecondNo = Answer)
//  3. POST credentials + captcha answer
func (c *Client) Login() error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	return c.loginLocked()
}

func (c *Client) loginLocked() error {
	log.Println("[scraper] Logging into EWU portal...")

	// Step 1: GET login page
	resp, err := c.http.Get(portalBase + "/")
	if err != nil {
		return fmt.Errorf("failed to GET login page: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read login page: %w", err)
	}
	html := string(body)

	// Step 2: Extract captcha numbers from hidden fields
	firstNo, secondNo, err := extractCaptcha(html)
	if err != nil {
		return fmt.Errorf("failed to extract captcha: %w", err)
	}
	answer := firstNo + secondNo
	log.Printf("[scraper] Captcha: %d + %d = %d", firstNo, secondNo, answer)

	// Step 3: POST login form
	formData := url.Values{
		"Username": {config.App.EWUUsername},
		"Password": {config.App.EWUPassword},
		"Answer":   {strconv.Itoa(answer)},
		"FirstNo":  {strconv.Itoa(firstNo)},
		"SecondNo": {strconv.Itoa(secondNo)},
	}

	req, err := http.NewRequest("POST", portalBase+"/", strings.NewReader(formData.Encode()))
	if err != nil {
		return fmt.Errorf("failed to build POST request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124 Safari/537.36")
	req.Header.Set("Referer", portalBase+"/")

	loginResp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("login POST failed: %w", err)
	}
	defer loginResp.Body.Close()

	// Check we landed on the home page
	if loginResp.Request.URL.Path == "/" || loginResp.Request.URL.Path == "/Account/Login" {
		c.loggedIn = false
		return fmt.Errorf("login failed: still on login page. Check credentials")
	}

	c.loggedIn = true
	log.Printf("[scraper] Login successful! Session active at: %s", loginResp.Request.URL.String())
	return nil
}

// EnsureLoggedIn logs in if not already authenticated.
func (c *Client) EnsureLoggedIn() error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	if !c.loggedIn {
		return c.loginLocked()
	}
	return nil
}

// InvalidateSession marks the session as expired so the next call re-logs in.
func (c *Client) InvalidateSession() {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.loggedIn = false
}

// Relogin forces a fresh login under the client lock.
func (c *Client) Relogin() error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.loggedIn = false
	return c.loginLocked()
}

// extractCaptcha parses FirstNo and SecondNo from the HTML hidden input fields.
func extractCaptcha(html string) (int, int, error) {
	reFirst := regexp.MustCompile(`name="FirstNo"\s+value="(\d+)"`)
	reSecond := regexp.MustCompile(`name="SecondNo"\s+value="(\d+)"`)

	firstMatch := reFirst.FindStringSubmatch(html)
	if len(firstMatch) < 2 {
		return 0, 0, fmt.Errorf("FirstNo not found in page")
	}

	secondMatch := reSecond.FindStringSubmatch(html)
	if len(secondMatch) < 2 {
		return 0, 0, fmt.Errorf("SecondNo not found in page")
	}

	first, _ := strconv.Atoi(firstMatch[1])
	second, _ := strconv.Atoi(secondMatch[1])
	return first, second, nil
}
