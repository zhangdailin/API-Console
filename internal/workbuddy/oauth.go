package workbuddy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"orchids-api/internal/httpclient"
	"strings"
	"time"

	"encoding/json"

	"orchids-api/internal/util"
)

// ErrAuthPending is returned while the browser authorization has not completed.
// The upstream reports it as business code 11217 ("login ing...") on HTTP 200.
var ErrAuthPending = errors.New("workbuddy authorization is still pending")

// ErrAuthUnavailable means the authorization endpoint could not be reached at
// all (DNS, TCP, TLS, proxy or timeout). It is deliberately distinct from an
// upstream rejection so operators are not sent chasing the wrong cause.
var ErrAuthUnavailable = errors.New("workbuddy authorization endpoint is unreachable")

// ErrAuthRejected means the endpoint answered but refused the transaction. The
// wrapped error carries the status and the upstream business code.
var ErrAuthRejected = errors.New("workbuddy authorization was rejected")

// authPollTimeout bounds one token poll request.
const authPollTimeout = 20 * time.Second

// StartAuthLogin asks the upstream for a login transaction. The returned URL is
// the official WorkBuddy login page; opening it and completing the Keycloak
// sign-in authorizes the transaction identified by State.
func (c *Client) StartAuthLogin(ctx context.Context, LoginClientVersion string) (state, authURL string, err error) {
	if c == nil {
		return "", "", fmt.Errorf("workbuddy client is nil")
	}
	reqCtx, cancel := context.WithTimeout(ctx, authPollTimeout)
	defer cancel()

	endpoint := c.baseURL + "/v2/plugin/auth/state?platform=workbuddy-ai"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader("{}"))
	if err != nil {
		return "", "", fmt.Errorf("failed to create workbuddy auth request: %w", err)
	}
	applyHeaders(req, "", "", "application/json")

	resp, raw, err := httpclient.DoReadBody(c.httpClient, req, 64<<10)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrAuthUnavailable, err)
	}
	data, err := unwrapEnvelope(resp.StatusCode, raw)
	if err != nil {
		return "", "", fmt.Errorf("%w: %v", ErrAuthRejected, err)
	}

	var payload struct {
		State   string `json:"state"`
		AuthURL string `json:"authUrl"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", "", fmt.Errorf("%w: undecodable auth response: %v", ErrAuthRejected, err)
	}
	state = strings.TrimSpace(payload.State)
	authURL = strings.TrimSpace(payload.AuthURL)
	if state == "" || authURL == "" {
		return "", "", fmt.Errorf("%w: auth response is missing state or authUrl", ErrAuthRejected)
	}
	if LoginClientVersion != "" {
		if parsed, parseErr := url.Parse(authURL); parseErr == nil && parsed.Query().Get("version") == "" {
			query := parsed.Query()
			query.Set("version", LoginClientVersion)
			parsed.RawQuery = query.Encode()
			authURL = parsed.String()
		}
	}
	// Only the official login page may ever be handed to a browser.
	if host := util.HostOf(authURL); host != "" && !strings.EqualFold(host, util.HostOf(c.baseURL)) && !strings.EqualFold(host, "www.workbuddy.ai") {
		return "", "", fmt.Errorf("%w: auth response pointed at an unexpected host %q", ErrAuthRejected, host)
	}
	return state, authURL, nil
}

// PollAuthLogin exchanges one completed login transaction for credentials.
// ErrAuthPending means the browser step is not finished yet.
func (c *Client) PollAuthLogin(ctx context.Context, state string) (Credentials, error) {
	if c == nil {
		return Credentials{}, fmt.Errorf("workbuddy client is nil")
	}
	state = strings.TrimSpace(state)
	if state == "" {
		return Credentials{}, fmt.Errorf("workbuddy login state is empty")
	}
	reqCtx, cancel := context.WithTimeout(ctx, authPollTimeout)
	defer cancel()

	endpoint := c.baseURL + "/v2/plugin/auth/token?state=" + url.QueryEscape(state)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Credentials{}, fmt.Errorf("failed to create workbuddy token request: %w", err)
	}
	applyHeaders(req, "", "", "application/json")

	resp, raw, err := httpclient.DoReadBody(c.httpClient, req, 64<<10)
	if err != nil {
		return Credentials{}, fmt.Errorf("%w: %v", ErrAuthUnavailable, err)
	}

	if code := envelopeCode(raw); code == CodeLoginPending {
		return Credentials{}, ErrAuthPending
	}
	data, err := unwrapEnvelope(resp.StatusCode, raw)
	if err != nil {
		if errors.Is(err, ErrAuthPending) {
			return Credentials{}, ErrAuthPending
		}
		return Credentials{}, fmt.Errorf("%w: %v", ErrAuthRejected, err)
	}

	var payload struct {
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresIn    int64  `json:"expiresIn"`
		TokenType    string `json:"tokenType"`
		Scope        string `json:"scope"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return Credentials{}, fmt.Errorf("failed to decode workbuddy token response: %w", err)
	}
	if strings.TrimSpace(payload.AccessToken) == "" {
		return Credentials{}, fmt.Errorf("workbuddy token response carried no accessToken")
	}

	creds := Credentials{
		AccessToken:  strings.TrimSpace(payload.AccessToken),
		RefreshToken: strings.TrimSpace(payload.RefreshToken),
	}
	if payload.ExpiresIn > 0 {
		creds.ExpiresAt = time.Now().Add(time.Duration(payload.ExpiresIn) * time.Second)
	}
	if claims := DecodeClaims(creds.AccessToken); claims.ExpiresAt > 0 {
		creds.ExpiresAt = time.Unix(claims.ExpiresAt, 0)
		creds.UID = claims.Sub
		creds.Email = claims.Email
	}
	return creds, nil
}

// FetchAccountIdentity reads the signed-in account profile for the given token.
// It is optional metadata; callers must tolerate its failure.
func (c *Client) FetchAccountIdentity(ctx context.Context, accessToken, state string) (uid, nickname, email string, err error) {
	if c == nil {
		return "", "", "", fmt.Errorf("workbuddy client is nil")
	}
	reqCtx, cancel := context.WithTimeout(ctx, authPollTimeout)
	defer cancel()

	endpoint := c.baseURL + "/v2/plugin/login/account"
	if state != "" {
		endpoint += "?state=" + url.QueryEscape(state)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", "", err
	}
	applyHeaders(req, accessToken, "", "application/json")

	resp, raw, err := httpclient.DoReadBody(c.httpClient, req, 64<<10)
	if err != nil {
		return "", "", "", err
	}
	data, err := unwrapEnvelope(resp.StatusCode, raw)
	if err != nil {
		return "", "", "", err
	}
	var payload struct {
		UID      string `json:"uid"`
		Nickname string `json:"nickname"`
		Email    string `json:"email"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", "", "", err
	}
	return strings.TrimSpace(payload.UID), strings.TrimSpace(payload.Nickname), strings.TrimSpace(payload.Email), nil
}

// envelopeCode returns the business code of a raw envelope body, or 0.
func envelopeCode(raw []byte) int {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return 0
	}
	var env struct {
		Code int `json:"code"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return 0
	}
	return env.Code
}

// ProbeReachability verifies that this process can actually open a connection to
// the WorkBuddy backend. It is a cheap control-plane read with no credentials,
// intended for startup diagnostics: a blocked egress path makes both the OAuth
// login and every inference request fail, and reporting that at boot is far
// cheaper to act on than debugging a per-request timeout later.
func (c *Client) ProbeReachability(ctx context.Context) error {
	if c == nil {
		return fmt.Errorf("workbuddy client is nil")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, c.baseURL+"/v3/config", nil)
	if err != nil {
		return err
	}
	applyHeaders(req, "", "", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrAuthUnavailable, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return nil
}
