package auth

import (
	"context"
	"fmt"

	rpctransport "github.com/catalystcommunity/csilgen/transports/go"
	localrp "github.com/catalystcommunity/linkkeys/sdks/local-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/local-rp/go/generated"
)

// tcpRPTransport is the production RPTransport. It carries CSIL-RPC calls to
// the "Rp" service with the API key in the envelope's auth field.
//
// The server's TLS certificate is a throwaway and is not pinned. Trust comes
// from the channel binding: after the TLS 1.3 handshake the server signs the
// TLS exporter with one of its domain signing keys, and localrp.DialBound
// checks that key against fingerprints. The API key is not sent until that
// proof verifies.
type tcpRPTransport struct {
	endpoint localrp.DomainEndpoint
	apiKey   string
	dialer   localrp.Transport
}

// newTCPRPTransport constructs the default production RPTransport.
// fingerprints are the fp= values of the RP domain's _linkkeys TXT record.
func newTCPRPTransport(addr string, fingerprints []string, apiKey string) *tcpRPTransport {
	return &tcpRPTransport{
		endpoint: localrp.DomainEndpoint{Fingerprints: fingerprints, TCPAddr: addr},
		apiKey:   apiKey,
		dialer:   localrp.NewStdTransport(),
	}
}

// Call implements RPTransport: dial, verify the channel binding, send one API-key-authenticated
// CSIL-RPC request to the "Rp" service, and return the response payload.
func (t *tcpRPTransport) Call(_ context.Context, op string, payload []byte) ([]byte, error) {
	conn, err := localrp.DialBound(t.dialer, &t.endpoint)
	if err != nil {
		return nil, fmt.Errorf("dial RP: %w", err)
	}
	defer conn.Close()
	carrier := conn.Carrier()

	req := rpctransport.NewRpcRequest("Rp", op, payload).WithAuth(t.apiKey)
	frame, err := req.Encode()
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	if err := carrier.SendFrame(frame); err != nil {
		return nil, fmt.Errorf("send frame: %w", err)
	}

	respBytes, err := carrier.RecvFrame()
	if err != nil {
		return nil, fmt.Errorf("recv frame: %w", err)
	}
	if respBytes == nil {
		return nil, fmt.Errorf("connection closed before response")
	}

	resp, err := rpctransport.DecodeRpcResponse(respBytes)
	if err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if err := resp.AsTransportError(); err != nil {
		return nil, fmt.Errorf("Rp/%s: %w", op, err)
	}
	// Since LinkKeys 0.16.11 the Rp operations reply status 0 with a variant:
	// the success type, or RpError for a refusal (for example
	// application_mismatch). Return the refusal as an error, so the caller
	// does not decode it as the success type.
	if resp.Variant != nil && *resp.Variant == "RpError" {
		rpErr, err := api.DecodeRpError(resp.Payload)
		if err != nil {
			return nil, fmt.Errorf("Rp/%s: undecodable RpError reply: %w", op, err)
		}
		return nil, &RPError{Op: op, Code: rpErr.Code, Message: rpErr.Message}
	}
	return resp.Payload, nil
}

// RPError is a refusal that the RP server returned as the RpError reply
// variant.
type RPError struct {
	Op      string
	Code    api.RpErrorCode
	Message string
}

func (e *RPError) Error() string {
	code, err := e.Code.MarshalText()
	if err != nil {
		code = []byte(fmt.Sprintf("code %d", e.Code))
	}
	return fmt.Sprintf("Rp/%s refused: %s: %s", e.Op, code, e.Message)
}
