package controlhost

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

func newClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			// Connect directly to the configured origin. Never consult proxy variables.
			DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    5 * time.Second,
			MaxResponseHeaderBytes: ctrl.MaxBody,
			DisableCompression:     true,
			IdleConnTimeout:        30 * time.Second,
		},
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

var errReceiptConflict = errors.New("control server rejected the receipt")

func poll(ctx context.Context, client *http.Client, origin, token string, p ctrl.Poll) (ctrl.Reply, error) {
	var reply ctrl.Reply
	address, err := endpoint(origin)
	if err != nil {
		return reply, err
	}
	if err := p.Validate(); err != nil {
		return reply, err
	}
	data, err := json.Marshal(p)
	if err != nil || len(data) > ctrl.MaxBody {
		return reply, errors.New("invalid outbound poll")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return reply, errors.New("control server connection failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict && p.Receipt != nil {
		return reply, errReceiptConflict
	}
	if resp.StatusCode != http.StatusOK {
		return reply, fmt.Errorf("control poll returned HTTP %d", resp.StatusCode)
	}
	b, err := readBounded(resp.Body, ctrl.MaxBody)
	if err != nil {
		return reply, errors.New("invalid control response body")
	}
	err = ctrl.Decode(b, &reply)
	return reply, err
}
