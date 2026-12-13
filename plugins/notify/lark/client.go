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

// rateLimited are Feishu codes saying the request was throttled: 99991400 is
// the app-wide frequency limit (documented in the Lark Go SDK), 230020 the IM
// operation frequency limit (Feishu IM error codes).
var rateLimited = map[int]bool{99991400: true, 230020: true}

// client is the minimal Feishu HTTP client: tenant token, send, update.
type client struct {
	base, appID, secret string
	// idType is the Feishu ID type people are named by (user_id or open_id).
	idType string
	hc     *http.Client
	now    func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func newClient(base, appID, secret, idType string, hc *http.Client) *client {
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Second}
	}
	return &client{base: strings.TrimRight(base, "/"), appID: appID, secret: secret, idType: idType, hc: hc, now: time.Now}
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

// send delivers a card to the person (their Feishu ID of idType) and returns
// the message ID.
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
	err = c.do(ctx, http.MethodPost, "/open-apis/im/v1/messages?receive_id_type="+c.idType, tok, map[string]string{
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
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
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
		return &apiError{method: method, path: path, code: env.Code, msg: env.Msg}
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("lark: %s %s: http %d", method, path, resp.StatusCode)
	}
	return nil
}

// apiError is Feishu answering a request with a non-zero code: the request
// arrived and was refused, unlike a transport failure.
type apiError struct {
	method, path string
	code         int
	msg          string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("lark: %s %s: code %d: %s", e.method, e.path, e.code, e.msg)
}

// lasting says the refusal is about the request itself, not the token or the
// call rate: trying again later will not help.
func (e *apiError) lasting() bool { return !tokenRejected[e.code] && !rateLimited[e.code] }

// dropToken forgets the cached token if it is still the rejected one.
func (c *client) dropToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == token {
		c.token = ""
	}
}

// createChat creates a topic-mode group (话题群) as the app, with the people
// (Feishu IDs of idType), and returns its chat_id.
func (c *client) createChat(ctx context.Context, name, description string, userIDs []string) (string, error) {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		apiResp
		Data struct {
			ChatID string `json:"chat_id"`
		} `json:"data"`
	}
	err = c.do(ctx, http.MethodPost, "/open-apis/im/v1/chats?user_id_type="+c.idType, tok, map[string]any{
		"name": name, "description": description, "user_id_list": userIDs,
		"chat_mode": "group", "group_message_type": "thread",
	}, &out)
	if err != nil {
		return "", err
	}
	if out.Data.ChatID == "" {
		return "", errors.New("lark: createChat returned no chat_id")
	}
	return out.Data.ChatID, nil
}

// addMembers adds people (Feishu IDs of idType) to a chat.
func (c *client) addMembers(ctx context.Context, chatID string, userIDs []string) error {
	return c.members(ctx, http.MethodPost, chatID, userIDs)
}

// removeMembers removes people (Feishu IDs of idType) from a chat.
func (c *client) removeMembers(ctx context.Context, chatID string, userIDs []string) error {
	return c.members(ctx, http.MethodDelete, chatID, userIDs)
}

func (c *client) members(ctx context.Context, method, chatID string, userIDs []string) error {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return err
	}
	var out struct{ apiResp }
	return c.do(ctx, method, "/open-apis/im/v1/chats/"+url.PathEscape(chatID)+"/members?member_id_type="+c.idType, tok,
		map[string]any{"id_list": userIDs}, &out)
}

// renameChat changes a chat's name.
func (c *client) renameChat(ctx context.Context, chatID, name string) error {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return err
	}
	var out struct{ apiResp }
	return c.do(ctx, http.MethodPut, "/open-apis/im/v1/chats/"+url.PathEscape(chatID), tok,
		map[string]string{"name": name}, &out)
}

// sendToChat posts a message into a chat and returns its message ID.
func (c *client) sendToChat(ctx context.Context, chatID, msgType string, content []byte) (string, error) {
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
	err = c.do(ctx, http.MethodPost, "/open-apis/im/v1/messages?receive_id_type=chat_id", tok, map[string]string{
		"receive_id": chatID, "msg_type": msgType, "content": string(content),
	}, &out)
	if err != nil {
		return "", err
	}
	if out.Data.MessageID == "" {
		return "", errors.New("lark: sendToChat returned no message_id")
	}
	return out.Data.MessageID, nil
}

// replyInThread replies to rootID inside its topic and returns the new message ID.
func (c *client) replyInThread(ctx context.Context, rootID, msgType string, content []byte) (string, error) {
	return c.replyTo(ctx, rootID, msgType, content, true)
}

// replyTo replies to messageID, inside its topic when inThread, and returns
// the new message ID.
func (c *client) replyTo(ctx context.Context, messageID, msgType string, content []byte, inThread bool) (string, error) {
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
	err = c.do(ctx, http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reply", tok, map[string]any{
		"msg_type": msgType, "content": string(content), "reply_in_thread": inThread,
	}, &out)
	if err != nil {
		return "", err
	}
	if out.Data.MessageID == "" {
		return "", errors.New("lark: reply returned no message_id")
	}
	return out.Data.MessageID, nil
}

// react adds an emoji reaction (emojiType, e.g. "DONE") to a message.
func (c *client) react(ctx context.Context, messageID, emojiType string) error {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return err
	}
	var out apiResp
	return c.do(ctx, http.MethodPost, "/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions", tok,
		obj{"reaction_type": obj{"emoji_type": emojiType}}, &out)
}

// botOpenID is this app's bot open_id (to tell its @ from others').
func (c *client) botOpenID(ctx context.Context) (string, error) {
	tok, err := c.tenantToken(ctx)
	if err != nil {
		return "", err
	}
	var out struct {
		apiResp
		Bot struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	if err = c.do(ctx, http.MethodGet, "/open-apis/bot/v3/info", tok, nil, &out); err != nil {
		return "", err
	}
	if out.Bot.OpenID == "" {
		return "", errors.New("lark: bot info returned no open_id")
	}
	return out.Bot.OpenID, nil
}
