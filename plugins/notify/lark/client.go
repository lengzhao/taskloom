package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const tokenSkew = 5 * time.Minute

// tokenRejected are Feishu codes saying the access token itself is invalid
// or expired: the cached token is dropped so the next call fetches a new one.
var tokenRejected = map[int]bool{99991663: true, 99991664: true, 99991668: true}

// client is the minimal Feishu HTTP client: tenant token, send, update.
type client struct {
	base, appID, secret string
	hc                  *http.Client
	now                 func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func newClient(base, appID, secret string, hc *http.Client) *client {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &client{base: strings.TrimRight(base, "/"), appID: appID, secret: secret, hc: hc, now: time.Now}
}

// apiResp is the envelope every Feishu endpoint returns.
type apiResp struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
}

func (c *client) tenantToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.now().Before(c.expires) {
		return c.token, nil
	}
	var out struct {
		apiResp
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	err := c.do(ctx, http.MethodPost, "/open-apis/auth/v3/tenant_access_token/internal", "",
		map[string]string{"app_id": c.appID, "app_secret": c.secret}, &out)
	if err != nil {
		return "", err
	}
	if out.Token == "" {
		return "", errors.New("lark: empty tenant token")
	}
	c.token = out.Token
	c.expires = c.now().Add(time.Duration(out.Expire)*time.Second - tokenSkew)
	return c.token, nil
}

// send delivers a card to the user (Feishu user_id) and returns the message ID.
func (c *client) send(ctx context.Context, userID string, card []byte) (string, error) {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		apiResp
		Data struct {
			MessageID string `json:"message_id"`
		} `json:"data"`
	}
	err = c.do(ctx, http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=user_id", tok, map[string]string{
		"receive_id": userID, "msg_type": "interactive", "content": string(card),
	}, &out)
	if err != nil {
		return "", err
	}
	if out.Data.MessageID == "" {
		return "", errors.New("lark: send returned no message_id")
	}
	return out.Data.MessageID, nil
}

// update replaces the content of a previously sent card.
func (c *client) update(ctx context.Context, messageID string, card []byte) error {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return err
	}
	var out struct{ apiResp }
	return c.do(ctx, http.MethodPatch, "/open-apis/im/v1/messages/"+url.PathEscape(messageID), tok,
		map[string]string{"content": string(card)}, &out)
}

// do performs one JSON request and turns a non-zero Feishu code into an error.
// out must embed apiResp.
func (c *client) do(ctx context.Context, method, path, token string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("lark: %s %s: http %d: undecodable response", method, path, resp.StatusCode)
	}
	var env apiResp
	_ = json.Unmarshal(data, &env)
	if env.Code != 0 {
		if token != "" && tokenRejected[env.Code] {
			c.dropToken(token)
		}
		return fmt.Errorf("lark: %s %s: code %d: %s", method, path, env.Code, env.Msg)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("lark: %s %s: http %d", method, path, resp.StatusCode)
	}
	return nil
}

// dropToken forgets the cached token if it is still the rejected one.
func (c *client) dropToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
	}
}
