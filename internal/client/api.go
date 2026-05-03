package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type API struct {
	baseURL string
	client  *http.Client
}

type deviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

type apiError struct {
	Error string `json:"error"`
}

func NewAPI(serverURL string) *API {
	return &API{
		baseURL: strings.TrimRight(serverURL, "/"),
		client:  &http.Client{Timeout: 20 * time.Second},
	}
}

func (api *API) Login(ctx context.Context, out io.Writer) (string, time.Time, error) {
	device, err := api.createDeviceCode(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	if device.Interval <= 0 {
		device.Interval = 5
	}

	fmt.Fprintf(out, "Open this URL:\n\n  %s\n\nEnter this code:\n\n  %s\n\nWaiting for authorization", device.VerificationURI, device.UserCode)

	ticker := time.NewTicker(time.Duration(device.Interval) * time.Second)
	defer ticker.Stop()

	deadline := time.Now().Add(time.Duration(device.ExpiresIn) * time.Second)
	for {
		token, retryAfter, err := api.pollDeviceCode(ctx, device.DeviceCode)
		if err == nil {
			fmt.Fprintln(out)
			return token.AccessToken, time.Now().Add(time.Duration(token.ExpiresIn) * time.Second), nil
		}
		if !errors.Is(err, errAuthorizationPending) && !errors.Is(err, errSlowDown) {
			fmt.Fprintln(out)
			return "", time.Time{}, err
		}
		fmt.Fprint(out, ".")

		wait := time.Duration(device.Interval) * time.Second
		if retryAfter > wait {
			wait = retryAfter
		}
		if time.Now().Add(wait).After(deadline) {
			fmt.Fprintln(out)
			return "", time.Time{}, errors.New("device code expired")
		}

		select {
		case <-ctx.Done():
			fmt.Fprintln(out)
			return "", time.Time{}, ctx.Err()
		case <-time.After(wait):
		case <-ticker.C:
		}
	}
}

func (api *API) Logout(ctx context.Context, token string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.baseURL+"/api/logout", nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := api.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return decodeAPIStatus(resp)
	}
	return nil
}

func (api *API) createDeviceCode(ctx context.Context) (deviceCodeResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.baseURL+"/api/device-codes", nil)
	if err != nil {
		return deviceCodeResponse{}, err
	}
	resp, err := api.client.Do(req)
	if err != nil {
		return deviceCodeResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return deviceCodeResponse{}, decodeAPIStatus(resp)
	}
	var out deviceCodeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return deviceCodeResponse{}, err
	}
	return out, nil
}

var (
	errAuthorizationPending = errors.New("authorization_pending")
	errSlowDown             = errors.New("slow_down")
)

func (api *API) pollDeviceCode(ctx context.Context, deviceCode string) (tokenResponse, time.Duration, error) {
	body, _ := json.Marshal(map[string]string{"device_code": deviceCode})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.baseURL+"/api/device-codes/poll", bytes.NewReader(body))
	if err != nil {
		return tokenResponse{}, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := api.client.Do(req)
	if err != nil {
		return tokenResponse{}, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusAccepted {
		return tokenResponse{}, 0, errAuthorizationPending
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return tokenResponse{}, 2 * time.Second, errSlowDown
	}
	if resp.StatusCode >= 400 {
		return tokenResponse{}, 0, decodeAPIStatus(resp)
	}

	var out tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return tokenResponse{}, 0, err
	}
	if !strings.EqualFold(out.TokenType, "Bearer") || out.AccessToken == "" {
		return tokenResponse{}, 0, errors.New("server returned an invalid token response")
	}
	return out, 0, nil
}

func decodeAPIStatus(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var apiErr apiError
	if err := json.Unmarshal(body, &apiErr); err == nil && apiErr.Error != "" {
		return fmt.Errorf("%s: %s", resp.Status, apiErr.Error)
	}
	if len(body) > 0 {
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return fmt.Errorf("%s", resp.Status)
}
