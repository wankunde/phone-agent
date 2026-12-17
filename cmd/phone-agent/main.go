package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"phone-agent/internal/app"
	"phone-agent/internal/domain"
	"phone-agent/internal/provider"
	"phone-agent/internal/server"
	"phone-agent/internal/store"
	"phone-agent/internal/webdist"
)

const version = "0.1.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "phone-agent:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(`phone-agent - a self-hosted mobile control plane for local coding agents

Usage:
  phone-agent serve [flags]
  phone-agent pair [--name NAME] [--socket PATH]
  phone-agent devices [--socket PATH]
  phone-agent revoke DEVICE_ID [--socket PATH]
  phone-agent reclaim SESSION_ID [--socket PATH]
  phone-agent version`)
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "pair":
		return pair(args[1:])
	case "devices":
		return devices(args[1:])
	case "revoke":
		if len(args) < 2 {
			return errors.New("device ID is required")
		}
		return adminPost(defaultSocket(), "/devices/"+url.PathEscape(args[1])+"/revoke", map[string]any{}, args[2:])
	case "reclaim":
		if len(args) < 2 {
			return errors.New("session ID is required")
		}
		return adminPost(defaultSocket(), "/sessions/"+url.PathEscape(args[1])+"/control", map[string]any{"action": "reclaim"}, args[2:])
	case "version":
		fmt.Println(version)
		return nil
	case "help", "--help", "-h":
		usage()
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func defaultDataDir() string {
	if value := os.Getenv("PHONE_AGENT_DATA_DIR"); value != "" {
		return value
	}
	base, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".config", "phone-agent")
	}
	return filepath.Join(base, "phone-agent")
}

func defaultSocket() string {
	return filepath.Join(defaultDataDir(), "control.sock")
}

func isLoopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func discoverPrivateIPv4() (string, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, address := range addresses {
			var ip net.IP
			switch value := address.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			}
			if ipv4 := ip.To4(); ipv4 != nil && ipv4.IsPrivate() {
				return ipv4.String(), nil
			}
		}
	}
	return "", errors.New("no private LAN IPv4 address found; pass --address with the computer's LAN IP")
}

func developmentLANOrigin(address, publicURL string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("invalid LAN address: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsPrivate() || ip.IsLoopback() {
		return "", errors.New("--dev-lan requires a private LAN IP such as 192.168.1.20, not a hostname or wildcard address")
	}
	if publicURL == "" {
		return "http://" + net.JoinHostPort(host, port), nil
	}
	parsed, err := url.Parse(publicURL)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" ||
		parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return "", errors.New("--dev-lan requires an http://LAN-IP:port --public-url")
	}
	if parsed.Hostname() != ip.String() || parsed.Port() != port {
		return "", errors.New("--dev-lan --public-url must match the exact LAN --address")
	}
	return strings.TrimRight(publicURL, "/"), nil
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	address := flags.String("address", "127.0.0.1:8787", "listen address")
	dataDir := flags.String("data-dir", defaultDataDir(), "persistent data directory")
	publicURL := flags.String("public-url", "", "public origin exposed by an HTTPS reverse proxy")
	devLAN := flags.Bool("dev-lan", false, "INSECURE: serve plain HTTP on a trusted private LAN for device testing")
	codexCommand := flags.String("codex", "codex", "Codex CLI executable")
	claudeCommand := flags.String("claude", "claude", "Claude CLI executable")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *devLAN {
		host, port, err := net.SplitHostPort(*address)
		if err != nil {
			return err
		}
		if host == "127.0.0.1" || host == "localhost" || host == "::1" {
			ip, discoverErr := discoverPrivateIPv4()
			if discoverErr != nil {
				return discoverErr
			}
			*address = net.JoinHostPort(ip, port)
		}
		*publicURL, err = developmentLANOrigin(*address, *publicURL)
		if err != nil {
			return err
		}
	} else {
		if !isLoopback(*address) {
			return errors.New("non-loopback access requires --dev-lan for trusted LAN testing or a loopback address behind an HTTPS reverse proxy")
		}
		if *publicURL != "" {
			parsed, err := url.Parse(*publicURL)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
				(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
				return errors.New("--public-url must be an https origin without a path, query, or credentials")
			}
		}
	}
	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(*dataDir, "state.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	registry := provider.NewRegistry(
		provider.CodexAdapter{Command: *codexCommand},
		provider.ClaudeAdapter{Command: *claudeCommand},
		provider.PTYAdapter{},
		provider.MockAdapter{},
	)
	manager := app.NewManager(st, registry)
	secureCookie := !*devLAN && strings.HasPrefix(*publicURL, "https://")
	web := server.New(st, manager, server.Config{PublicURL: *publicURL, Secure: secureCookie, DevLAN: *devLAN}, webdist.Handler())
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	defer listener.Close()
	httpServer := server.Serve(listener, web.Handler())
	socket := filepath.Join(*dataDir, "control.sock")
	adminListener, err := listenAdmin(socket)
	if err != nil {
		_ = httpServer.Close()
		return err
	}
	defer adminListener.Close()
	admin := server.NewAdmin(st, manager, *publicURL, web.DisconnectDevice)
	adminServer := server.Serve(adminListener, admin.Handler())
	log.Printf("Phone Agent %s listening on %s", version, listener.Addr())
	log.Printf("data: %s", *dataDir)
	if *devLAN {
		log.Printf("WARNING: insecure LAN test mode is enabled; traffic and session credentials are not encrypted")
		log.Printf("open on a trusted phone at: %s", *publicURL)
	}
	if *publicURL == "" {
		log.Printf("pairing disabled until --public-url is configured")
	} else {
		log.Printf("pair from the host with: phone-agent pair --socket %s", socket)
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
	_ = adminServer.Shutdown(ctx)
	_ = manager.Close(ctx)
	return nil
}

func listenAdmin(socket string) (net.Listener, error) {
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to replace non-socket control path %s", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func adminClient(socket string) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}
	return &http.Client{Transport: transport, Timeout: 10 * time.Second}
}

func pair(args []string) error {
	flags := flag.NewFlagSet("pair", flag.ContinueOnError)
	name := flags.String("name", "Phone", "device display name")
	socket := flags.String("socket", defaultSocket(), "local control socket")
	if err := flags.Parse(args); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"name": *name})
	request, _ := http.NewRequest(http.MethodPost, "http://phone-agent/pair", bytes.NewReader(body))
	response, err := adminClient(*socket).Do(request)
	if err != nil {
		return fmt.Errorf("connect to daemon: %w", err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusCreated {
		return errors.New(server.DecodeAdminError(data))
	}
	var result domain.PairingResult
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	fmt.Printf("Open this one-time link on your phone (expires in 10 minutes):\n%s\n\n", result.URL)
	printQR(result.URL)
	return nil
}

func printQR(value string) {
	code, err := qrcode.New(value, qrcode.Medium)
	if err != nil {
		return
	}
	bitmap := code.Bitmap()
	for _, row := range bitmap {
		for _, black := range row {
			if black {
				fmt.Print("\x1b[40m  ")
			} else {
				fmt.Print("\x1b[47m  ")
			}
		}
		fmt.Println("\x1b[0m")
	}
}

func devices(args []string) error {
	flags := flag.NewFlagSet("devices", flag.ContinueOnError)
	socket := flags.String("socket", defaultSocket(), "local control socket")
	if err := flags.Parse(args); err != nil {
		return err
	}
	request, _ := http.NewRequest(http.MethodGet, "http://phone-agent/devices", nil)
	response, err := adminClient(*socket).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var values []store.Device
	if err := json.NewDecoder(response.Body).Decode(&values); err != nil {
		return err
	}
	if len(values) == 0 {
		fmt.Println("No paired devices.")
		return nil
	}
	for _, device := range values {
		state := "active"
		if device.Revoked {
			state = "revoked"
		}
		fmt.Printf("%s\t%s\t%s\n", device.ID, device.Name, state)
	}
	return nil
}

func adminPost(socket, path string, body any, args []string) error {
	flags := flag.NewFlagSet("admin", flag.ContinueOnError)
	flagSocket := flags.String("socket", socket, "local control socket")
	if err := flags.Parse(args); err != nil {
		return err
	}
	data, _ := json.Marshal(body)
	request, _ := http.NewRequest(http.MethodPost, "http://phone-agent"+path, bytes.NewReader(data))
	response, err := adminClient(*flagSocket).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 {
		data, _ := io.ReadAll(response.Body)
		return errors.New(server.DecodeAdminError(data))
	}
	fmt.Println("Done.")
	return nil
}
