package main

import "testing"

func TestDevelopmentLANOriginOnlyAcceptsPrivateLAN(t *testing.T) {
	origin, err := developmentLANOrigin("192.168.1.20:8787", "")
	if err != nil {
		t.Fatal(err)
	}
	if origin != "http://192.168.1.20:8787" {
		t.Fatalf("origin = %q", origin)
	}
	if _, err := developmentLANOrigin("8.8.8.8:8787", ""); err == nil {
		t.Fatal("public IP was accepted in development LAN mode")
	}
	if _, err := developmentLANOrigin("127.0.0.1:8787", ""); err == nil {
		t.Fatal("loopback IP was accepted as a LAN address")
	}
	if _, err := developmentLANOrigin("192.168.1.20:8787", "http://192.168.1.21:8787"); err == nil {
		t.Fatal("mismatched public origin was accepted")
	}
}
