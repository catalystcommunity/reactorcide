// Package vcsstarcsil is the coordinator's CSIL-RPC carrier for VCSStar. It
// implements the Transport of the VCSStar Go client library
// (github.com/catalystcommunity/vcsstar/clients/go) with the envelope-in-body HTTP
// profile: POST {baseURL}/csil/v1/rpc, application/cbor, envelope {v,
// service, op, payload, ?auth}. VCSStar reads the API token from the
// envelope "auth" field. The token is a VCSStar API token (`vcs_...`) of the
// Reactorcide service account. It is never logged.
package vcsstarcsil

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	rpctransport "github.com/catalystcommunity/csilgen/transports/go"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/transportsecurity"
	api "github.com/catalystcommunity/vcsstar/clients/go"
)

const rpcPath = "/csil/v1/rpc"

// maxReplyBytes bounds one reply body.
const maxReplyBytes = 16 << 20

// Transport implements api.Transport.
type Transport struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
	// AllowInsecureTransport permits http:// for development only.
	AllowInsecureTransport bool
}

var _ api.Transport = (*Transport)(nil)

// CallReply sends one call and returns the reply variant and payload. A
// non-zero transport status is a *TransportError. The "ServiceError" arm is a
// *ServiceError.
func (t *Transport) CallReply(ctx context.Context, service, op string, req []byte) (api.WireReply, error) {
	if err := transportsecurity.ValidateURL(t.BaseURL, t.AllowInsecureTransport, "VCSStar API"); err != nil {
		return api.WireReply{}, &TransportError{Err: err}
	}
	rpcReq := rpctransport.NewRpcRequest(service, op, req)
	if t.Token != "" {
		rpcReq = rpcReq.WithAuth(t.Token)
	}
	body, err := rpcReq.Encode()
	if err != nil {
		return api.WireReply{}, &TransportError{Err: err}
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(t.BaseURL, "/")+rpcPath, bytes.NewReader(body))
	if err != nil {
		return api.WireReply{}, &TransportError{Err: err}
	}
	httpReq.Header.Set("Content-Type", "application/cbor")
	httpReq.Header.Set("Accept", "application/cbor")
	httpReq.Header.Set("User-Agent", "reactorcide-coordinator")

	client := t.HTTPClient
	if client == nil {
		client = &http.Client{}
	}
	client = transportsecurity.HTTPClient(client, t.AllowInsecureTransport, "VCSStar API")
	httpResp, err := client.Do(httpReq)
	if err != nil {
		return api.WireReply{}, &TransportError{Err: err}
	}
	defer httpResp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(httpResp.Body, maxReplyBytes))
	if err != nil {
		return api.WireReply{}, &TransportError{Err: err}
	}
	if httpResp.StatusCode < 200 || httpResp.StatusCode >= 300 {
		return api.WireReply{}, &TransportError{Err: fmt.Errorf("vcsstar %s/%s: http %d", service, op, httpResp.StatusCode)}
	}
	resp, err := rpctransport.DecodeRpcResponse(respBody)
	if err != nil {
		return api.WireReply{}, &TransportError{Err: fmt.Errorf("decode response envelope: %w", err)}
	}
	if !resp.Status.IsOk() {
		msg := ""
		if resp.Error != nil {
			msg = *resp.Error
		}
		return api.WireReply{}, &TransportError{Err: fmt.Errorf("vcsstar %s/%s: transport status %d: %s", service, op, resp.Status.Code(), msg)}
	}
	if resp.Variant != nil && *resp.Variant == "ServiceError" {
		se, derr := api.DecodeServiceError(resp.Payload)
		if derr != nil {
			return api.WireReply{}, &TransportError{Err: fmt.Errorf("undecodable ServiceError payload: %w", derr)}
		}
		return api.WireReply{}, &ServiceError{Service: service, Op: op, Code: se.Code, Message: se.Message}
	}
	return api.WireReply{Variant: resp.Variant, Payload: resp.Payload}, nil
}

// Call is CallReply without the variant.
func (t *Transport) Call(ctx context.Context, service, op string, req []byte) ([]byte, error) {
	reply, err := t.CallReply(ctx, service, op, req)
	if err != nil {
		return nil, err
	}
	return reply.Payload, nil
}

// TransportError is a carrier failure: no typed reply.
type TransportError struct {
	Err error
}

func (e *TransportError) Error() string { return "vcsstar transport error: " + e.Err.Error() }
func (e *TransportError) Unwrap() error { return e.Err }

// ServiceError is the error arm of a VCSStar operation.
type ServiceError struct {
	Service, Op string
	Code        uint64
	Message     string
}

func (e *ServiceError) Error() string {
	return fmt.Sprintf("vcsstar %s/%s: error %d: %s", e.Service, e.Op, e.Code, e.Message)
}
