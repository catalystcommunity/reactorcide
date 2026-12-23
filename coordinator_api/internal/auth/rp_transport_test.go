package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	rpctransport "github.com/catalystcommunity/csilgen/transports/go"
	localrp "github.com/catalystcommunity/linkkeys/sdks/local-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/local-rp/go/generated"
)

const testRPDomain = "rp.test"

// startFakeRPServer serves one connection: it answers Handshake/bind with a
// channel-binding proof by a fresh domain key, then answers one CSIL-RPC
// request with reply. It returns its address, the fingerprint of the domain
// key, and a channel that gets each request that arrives after the bind.
func startFakeRPServer(t *testing.T, reply rpctransport.RpcResponse) (string, string, <-chan []byte) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: testRPDomain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		t.Fatal(err)
	}
	keyProof, err := localrp.MakeChannelBindingProof(testRPDomain, api.ChannelBindingRoleServer, make([]byte, localrp.ExporterLen), seed)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	frame, err := reply.Encode()
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan []byte, 1)
	go func() {
		defer close(requests)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		carrier, err := rpctransport.NewStreamCarrierWithMaxFrame(conn, 1024*1024)
		if err != nil {
			return
		}
		if _, err := carrier.RecvFrame(); err != nil {
			return
		}
		state := conn.(*tls.Conn).ConnectionState()
		exporter, err := state.ExportKeyingMaterial(localrp.ExporterLabel, nil, localrp.ExporterLen)
		if err != nil {
			return
		}
		proof, err := localrp.MakeChannelBindingProof(testRPDomain, api.ChannelBindingRoleServer, exporter, seed)
		if err != nil {
			return
		}
		bindPayload, err := api.EncodeChannelBindResponse(api.ChannelBindResponse{ServerProof: proof})
		if err != nil {
			return
		}
		bindFrame, err := rpctransport.NewRpcResponseOk("ChannelBindResponse", bindPayload).Encode()
		if err != nil || carrier.SendFrame(bindFrame) != nil {
			return
		}
		request, err := carrier.RecvFrame()
		if err != nil || request == nil {
			return
		}
		requests <- request
		_ = carrier.SendFrame(frame)
	}()
	return ln.Addr().String(), localrp.Fingerprint(keyProof.PublicKey), requests
}

func newTestTCPRPTransport(addr, fingerprint string) *tcpRPTransport {
	return newTCPRPTransport(addr, []string{fingerprint}, "test-key")
}

// The API key must not leave the coordinator until the server proves the
// configured domain.
func TestTCPRPTransportSendsNothingToUnpinnedServer(t *testing.T) {
	addr, _, requests := startFakeRPServer(t, rpctransport.NewRpcResponseOk("RpSignResponse", nil))

	_, err := newTestTCPRPTransport(addr, strings.Repeat("0", 64)).Call(context.Background(), "sign-request", nil)
	if err == nil || !strings.Contains(err.Error(), "channel binding") {
		t.Fatalf("Call() error = %v, want a channel binding error", err)
	}
	if request, ok := <-requests; ok {
		t.Fatalf("server got a %d-byte request after a failed binding", len(request))
	}
}

func TestTCPRPTransportReturnsSuccessVariantPayload(t *testing.T) {
	payload := mustEncode(api.EncodeRpSignResponse(api.RpSignResponse{SignedRequest: "signed"}))
	addr, fp, _ := startFakeRPServer(t, rpctransport.NewRpcResponseOk("RpSignResponse", payload))

	got, err := newTestTCPRPTransport(addr, fp).Call(context.Background(), "sign-request", nil)
	if err != nil {
		t.Fatalf("Call() error = %v", err)
	}
	resp, err := api.DecodeRpSignResponse(got)
	if err != nil || resp.SignedRequest != "signed" {
		t.Fatalf("decoded reply = %+v, %v", resp, err)
	}
}

// Since LinkKeys 0.16.11 an Rp refusal is the RpError reply variant with
// status 0. The transport must return it as an error, not as a payload.
func TestTCPRPTransportReturnsRpErrorVariantAsError(t *testing.T) {
	payload := mustEncode(api.EncodeRpError(api.RpError{Code: api.RpErrorCodeApplicationMismatch, Message: "token is for another application"}))
	addr, fp, _ := startFakeRPServer(t, rpctransport.NewRpcResponseOk("RpError", payload))

	_, err := newTestTCPRPTransport(addr, fp).Call(context.Background(), "decrypt-token", nil)
	var rpErr *RPError
	if !errors.As(err, &rpErr) {
		t.Fatalf("Call() error = %v, want *RPError", err)
	}
	if rpErr.Code != api.RpErrorCodeApplicationMismatch || rpErr.Op != "decrypt-token" {
		t.Errorf("RPError = %+v", rpErr)
	}
	if !strings.Contains(err.Error(), "application_mismatch") {
		t.Errorf("error %q does not name the code", err)
	}
}
