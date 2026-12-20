package axle

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client calls the Axle rewards API.
type Client struct {
	BaseURL  string
	Token    string
	Username string
	Password string
	SiteID   string
	HTTP     *http.Client

	mu     sync.Mutex
	token  string
	expiry time.Time
}

func New(baseURL, username, password, siteID string) *Client {
	if baseURL == "" {
		baseURL = "https://api.axle.energy"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Client{
		BaseURL:  baseURL,
		Username: username,
		Password: password,
		SiteID:   siteID,
		HTTP:     &http.Client{Timeout: 30 * time.Second},
	}
}

func NewWithToken(baseURL, token string) *Client {
	if baseURL == "" {
		baseURL = "https://api.axle.energy"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	return &Client{
		BaseURL: baseURL,
		Token:   token,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) FetchEvent(ctx context.Context) (*HomeAssistantEvent, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/vpp/home-assistant/event", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("axle event: %s", resp.Status)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var e HomeAssistantEvent
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, err
	}
	return &e, nil
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && time.Now().Before(c.expiry.Add(-30*time.Second)) {
		return c.token, nil
	}
	form := url.Values{}
	form.Set("username", c.Username)
	form.Set("password", c.Password)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/auth/token-form", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("axle auth: %s", resp.Status)
	}
	var ar AuthResponse
	if err := json.NewDecoder(resp.Body).Decode(&ar); err != nil {
		return "", err
	}
	c.token = ar.AccessToken
	if ar.ExpiresIn > 0 {
		c.expiry = time.Now().Add(time.Duration(ar.ExpiresIn) * time.Second)
	} else {
		c.expiry = time.Now().Add(55 * time.Minute)
	}
	return c.token, nil
}

func (c *Client) get(ctx context.Context, path string, out interface{}) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("axle %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) FetchBalance(ctx context.Context) (*BalanceInfoResponse, error) {
	var b BalanceInfoResponse
	if err := c.get(ctx, "/rewards/"+c.SiteID+"/info", &b); err != nil {
		return nil, err
	}
	return &b, nil
}

func (c *Client) FetchTransactions(ctx context.Context) (*TransactionDataResponse, error) {
	var t TransactionDataResponse
	if err := c.get(ctx, "/rewards/"+c.SiteID+"/transactions", &t); err != nil {
		return nil, err
	}
	return &t, nil
}
