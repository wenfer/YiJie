package jellyfin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"strings"

	"yijie/internal/config"
)

type discoveryResponse struct {
	Address         string `json:"Address"`
	Id              string `json:"Id"`
	Name            string `json:"Name"`
	EndpointAddress string `json:"EndpointAddress,omitempty"`
}

// StartUDPDiscovery runs the Jellyfin UDP 7359 LAN auto-discovery responder (FR-14).
func StartUDPDiscovery(ctx context.Context, cfgMgr *config.Manager, logger *slog.Logger) error {
	c := cfgMgr.Get()
	if !c.EnableUDPDiscovery || c.UDPPort <= 0 {
		return nil
	}
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: c.UDPPort}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return fmt.Errorf("listen udp %d: %w", c.UDPPort, err)
	}

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	go func() {
		buf := make([]byte, 1024)
		for {
			n, remote, err := conn.ReadFromUDP(buf)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				continue
			}
			msg := strings.ToLower(strings.TrimSpace(string(buf[:n])))
			if !strings.Contains(msg, "jellyfinserver") && !strings.Contains(msg, "who is") {
				continue
			}
			cur := cfgMgr.Get()
			respAddr := fmt.Sprintf("http://%s%s", localAddressFor(remote.IP), normalizeListenPort(cur.ListenAddr))
			payload, _ := json.Marshal(discoveryResponse{
				Address:         respAddr,
				Id:              cur.ServerID,
				Name:            cur.ServerName,
				EndpointAddress: respAddr,
			})
			if _, wErr := conn.WriteToUDP(payload, remote); wErr != nil && logger != nil {
				logger.Debug("udp discovery write failed", "err", wErr.Error())
			}
		}
	}()
	return nil
}

func normalizeListenPort(listenAddr string) string {
	if strings.HasPrefix(listenAddr, ":") {
		return listenAddr
	}
	if idx := strings.LastIndex(listenAddr, ":"); idx >= 0 {
		return listenAddr[idx:]
	}
	return ":8096"
}

func localAddressFor(peer net.IP) string {
	if peer != nil {
		if c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: peer, Port: 8096}); err == nil {
			defer c.Close()
			if la, ok := c.LocalAddr().(*net.UDPAddr); ok && la.IP != nil {
				return la.IP.String()
			}
		}
	}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, _ := iface.Addrs()
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
					return ipnet.IP.String()
				}
			}
		}
	}
	return "127.0.0.1"
}
