package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

func guardProxy() (addr string, stop func(), err error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: http.HandlerFunc(guard), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(l)
	return l.Addr().String(), func() { srv.Close() }, nil
}

func guard(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" {
		http.Error(w, "not a web address", 400)
		return
	}
	if _, err := webURL(r.URL.String()); err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, k := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Upgrade"} {
		out.Header.Del(k)
	}
	if err := behindProxy(out); err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	res, err := webHTTP.Transport.RoundTrip(out)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer res.Body.Close()
	for k, v := range res.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body)
}

func tunnel(w http.ResponseWriter, r *http.Request) {
	if _, err := webURL("https://" + r.Host); err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	up, err := dialWeb(r.Context(), r.Host)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer up.Close()
	down, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, buf); done <- struct{}{} }()
	go func() { io.Copy(down, up); done <- struct{}{} }()
	<-done
}

func dialWeb(ctx context.Context, host string) (net.Conn, error) {
	d := net.Dialer{Timeout: 10 * time.Second, Control: dialControl}
	p, err := http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: host}})
	if err != nil {
		return nil, err
	}
	if p == nil {
		return d.DialContext(ctx, "tcp", host)
	}
	if p.Scheme != "http" {
		return nil, errors.New("this kind of proxy is not supported")
	}
	if err := checkNames(ctx, host); err != nil {
		return nil, err
	}
	at := p.Host
	if p.Port() == "" {
		at = net.JoinHostPort(p.Hostname(), "80")
	}
	c, err := d.DialContext(ctx, "tcp", at)
	if err != nil {
		return nil, err
	}
	auth := ""
	if p.User != nil {
		pw, _ := p.User.Password()
		auth = "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(p.User.Username()+":"+pw)) + "\r\n"
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n%s\r\n", host, host, auth)
	res, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err == nil && res.StatusCode != 200 {
		err = fmt.Errorf("the proxy answered %s", res.Status)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return c, nil
}

func checkNames(ctx context.Context, host string) error {
	if allowPrivate || host == allowHost {
		return nil
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	if err != nil {
		return nil
	}
	for _, ip := range ips {
		if !public(ip) {
			return errors.New("addresses on the local network are not allowed")
		}
	}
	return nil
}
