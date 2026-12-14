//go:build fakes

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/alternayte/parley/internal/fakes/apns"
	"github.com/alternayte/parley/internal/fakes/fcm"
	"github.com/alternayte/parley/internal/fakes/receiver"
	"github.com/alternayte/parley/internal/fakes/webpush"
)

func init() {
	commands = append(commands, command{"fake",
		"fake serve [--hosts fakes,localhost] [--ca-out path] [--base http://fakes]: run the fake APNs (9101, TLS), FCM (9102), Web Push (9103) and webhook receiver (9104, TLS) with a control API on 9100 (test builds only)",
		fakeCmd})
}

func fakeCmd(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "serve" {
		return usageErr("usage: parley fake serve")
	}
	fs := flag.NewFlagSet("fake serve", flag.ContinueOnError)
	hosts := fs.String("hosts", "fakes,localhost", "the host names of the TLS certificate")
	caOut := fs.String("ca-out", "", "write the CA certificate (PEM) here, for PARLEY_EXTRA_CA_FILE")
	base := fs.String("base", "http://localhost", "the scheme and host that Web Push endpoints and the control API name")
	if err := fs.Parse(args[1:]); err != nil {
		return usageErr("%v", err)
	}
	ca, cert, err := fakeCerts(strings.Split(*hosts, ","))
	if err != nil {
		return err
	}
	if *caOut != "" {
		if err := os.WriteFile(*caOut, ca, 0o644); err != nil {
			return err
		}
	}
	listen := func(port int) (net.Listener, error) { return net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port)) }
	la, err := listen(9101)
	if err != nil {
		return err
	}
	lf, err := listen(9102)
	if err != nil {
		return err
	}
	lw, err := listen(9103)
	if err != nil {
		return err
	}
	lr, err := listen(9104)
	if err != nil {
		return err
	}
	a := apns.Serve(la, cert)
	rcv := receiver.ServeTLS(lr, cert)
	defer rcv.Close()
	f := fcm.Serve(lf)
	w := webpush.Serve(lw, strings.TrimRight(*base, "/")+":9103")
	defer a.Close()
	defer f.Close()
	defer w.Close()

	mux := http.NewServeMux()
	reply := func(rw http.ResponseWriter, v any) {
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(v)
	}
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /apns/credentials", func(rw http.ResponseWriter, _ *http.Request) {
		reply(rw, map[string]string{"key_p8": a.KeyP8, "key_id": a.KeyID, "team_id": a.TeamID, "wrong_key_p8": apns.WrongKey()})
	})
	mux.HandleFunc("GET /fcm/service-account", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(f.ServiceAccount(r.URL.Query().Get("wrong") == "1"))
	})
	mux.HandleFunc("POST /webpush/subscribe", func(rw http.ResponseWriter, _ *http.Request) {
		id, sub := w.Subscribe()
		reply(rw, map[string]any{"id": id, "subscription": sub})
	})
	mux.HandleFunc("POST /apns/answer", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Token  string `json:"token"`
			Status int    `json:"status"`
			Reason string `json:"reason"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(rw, "bad body", http.StatusBadRequest)
			return
		}
		a.Answer(in.Token, apns.Answer{Status: in.Status, Reason: in.Reason})
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /received", func(rw http.ResponseWriter, r *http.Request) {
		type call struct {
			Path   string      `json:"path"`
			Header http.Header `json:"header"`
			Body   string      `json:"body"`
			Status int         `json:"status"`
		}
		out := []call{}
		for _, q := range rcv.Requests(r.URL.Query().Get("prefix")) {
			out = append(out, call{Path: q.Path, Header: q.Header, Body: string(q.Body), Status: q.Status})
		}
		reply(rw, out)
	})
	mux.HandleFunc("GET /deliveries", func(rw http.ResponseWriter, _ *http.Request) {
		reply(rw, map[string]any{"apns": a.Deliveries(), "fcm": f.Deliveries(), "webpush": w.Deliveries()})
	})
	srv := &http.Server{Addr: "0.0.0.0:9100", Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	fmt.Fprintf(os.Stderr, "fakes: APNs https://:9101, FCM http://:9102, Web Push http://:9103, receiver https://:9104, control http://:9100\n")
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// fakeCerts makes a CA and a server certificate for the hosts, signed by it.
func fakeCerts(hosts []string) (caPEM []byte, cert tls.Certificate, err error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, cert, err
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Parley test fakes CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, cert, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, cert, err
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: hosts[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	for _, h := range hosts {
		if ip := net.ParseIP(h); ip != nil {
			tpl.IPAddresses = append(tpl.IPAddresses, ip)
		} else {
			tpl.DNSNames = append(tpl.DNSNames, h)
		}
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, cert, err
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, caCert, &key.PublicKey, caKey)
	if err != nil {
		return nil, cert, err
	}
	cert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), cert, nil
}
