package credentialbroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// ManagementClient manages brokered secrets through the gateway's private
// Unix socket. It is intended for use through the management channel.
type ManagementClient struct {
	client *http.Client
}

// NewManagementClient prepares a client for the gateway's management socket.
func NewManagementClient(socket string) *ManagementClient {
	return &ManagementClient{client: &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialManagement(ctx, socket)
			},
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Status returns connected providers and usage of the audit allowances.
func (m *ManagementClient) Status(ctx context.Context) (BrokerStatus, error) {
	var status BrokerStatus
	body, err := m.request(ctx, http.MethodGet, providersPath, nil, http.StatusOK)
	if err != nil {
		return status, err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(&status); err != nil {
		return BrokerStatus{}, errors.New("cannot read credential broker status")
	}
	return status, nil
}

// RotateAudit starts a fresh audit file and reports the result.
func (m *ManagementClient) RotateAudit(ctx context.Context) (AuditRotation, error) {
	var rotation AuditRotation
	body, err := m.request(ctx, http.MethodPost, auditRotationPath, nil, http.StatusOK)
	if err != nil {
		return rotation, err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(&rotation); err != nil || rotation.Archive == "" {
		return AuditRotation{}, errors.New("cannot read the credential broker audit archive path")
	}
	return rotation, nil
}

// Put hands over or replaces the provider's token. The caller owns token.
func (m *ManagementClient) Put(ctx context.Context, id string, token []byte) error {
	if !validToken(token) {
		return errInvalidToken
	}
	return m.update(ctx, http.MethodPut, id, bytes.NewReader(token))
}

// Delete withdraws the provider's token.
func (m *ManagementClient) Delete(ctx context.Context, id string) error {
	return m.update(ctx, http.MethodDelete, id, nil)
}

func (m *ManagementClient) update(ctx context.Context, method, id string, token io.Reader) error {
	if !identifier(id) {
		return errors.New("give the ID of a connected Git provider")
	}
	body, err := m.request(ctx, method, providersPath+"/"+id, token, http.StatusNoContent)
	if err != nil {
		return err
	}
	return body.Close()
}

func (m *ManagementClient) request(ctx context.Context, method, path string, body io.Reader, want int) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://gateway"+path, body)
	if err != nil {
		return nil, errors.New("cannot create the credential broker management request")
	}
	res, err := m.client.Do(req)
	if err != nil {
		if errors.Is(err, errInvalidSocketPath) {
			return nil, errInvalidSocketPath
		}
		return nil, errors.New("cannot reach the gateway's credential broker management socket")
	}
	if res.StatusCode == want {
		return res.Body, nil
	}
	res.Body.Close()
	if path == auditRotationPath {
		if res.StatusCode == http.StatusConflict {
			return nil, errAuditArchiveExists
		}
		if res.StatusCode == http.StatusForbidden {
			return nil, errAuditDirectoryReadOnly
		}
		if res.StatusCode == http.StatusPreconditionFailed {
			return nil, errAuditMoved
		}
		return nil, errors.New("cannot rotate the credential broker audit file")
	}
	switch res.StatusCode {
	case http.StatusNotFound:
		return nil, errors.New("the credential broker does not recognise this provider ID")
	case http.StatusBadRequest:
		return nil, errInvalidToken
	default:
		return nil, errors.New("the credential broker rejected the management request")
	}
}
