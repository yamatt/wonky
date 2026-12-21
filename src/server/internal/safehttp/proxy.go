package safehttp

import (
	"io"
	"net"
	"net/http"
	"time"
)

// Proxy is a local HTTP/CONNECT proxy that checks every address it connects
// to against the same rule as Dialer: nothing private, loopback or
// link-local, unless allowPrivate says otherwise.
//
// It exists for a headless browser, which does its own networking and
// cannot be handed a DialContext the way an http.Client can. Point the
// browser's proxy-server flag at Addr and every request it makes — the page
// navigated to, and every subresource the page loads — is checked here
// before a single byte leaves the host, the same guard enrichment's own
// fetches already have.
type Proxy struct {
	ln        net.Listener
	srv       *http.Server
	transport *http.Transport
}

// NewProxy starts the proxy on a loopback port chosen by the kernel.
func NewProxy(allowPrivate bool, timeout time.Duration) (*Proxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &Proxy{
		ln: ln,
		transport: &http.Transport{
			DialContext:           Dialer(allowPrivate, timeout),
			ResponseHeaderTimeout: timeout,
			IdleConnTimeout:       60 * time.Second,
		},
	}
	p.srv = &http.Server{Handler: http.HandlerFunc(p.serve)}
	go p.srv.Serve(ln)
	return p, nil
}

// Addr is the proxy's own address, for a browser's --proxy-server flag.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// Close stops the proxy and closes any tunnel still open.
func (p *Proxy) Close() error { return p.srv.Close() }

func (p *Proxy) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	p.forward(w, r)
}

// connect handles an HTTPS tunnel. The browser asks to speak directly to
// r.Host; once the 200 is sent, everything that follows — the TLS
// handshake, the request itself — is opaque bytes passed straight through,
// exactly as if there were no proxy at all. The guard is in the dial, which
// Dialer (via the transport's DialContext) already refuses for a private
// address before a connection is ever opened.
func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	dest, err := p.transport.DialContext(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		dest.Close()
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	client, _, err := hj.Hijack()
	if err != nil {
		dest.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		dest.Close()
		client.Close()
		return
	}

	done := make(chan struct{})
	go func() {
		io.Copy(dest, client)
		close(done)
	}()
	io.Copy(client, dest)
	<-done
	dest.Close()
	client.Close()
}

// forward handles a plain HTTP request to an absolute URI — the form a
// proxy sees for an http:// address, as opposed to https://, which always
// arrives as a CONNECT.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request) {
	if r.URL.Host == "" {
		http.Error(w, "proxy requires an absolute URI", http.StatusBadRequest)
		return
	}
	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Connection")

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
