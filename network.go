package main

// The server only works in trusted networks, recognised by the router's MAC address.

import (
	"fmt"
	"net"
	"slices"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var pSendARP = iphlpapi.NewProc("SendARP")

func gatewayMACs() []string {
	size := uint32(32 << 10)
	var buf []byte
	for {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_INET, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0,
			(*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW {
			return nil
		}
	}
	var out []string
	for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); a != nil; a = a.Next {
		if a.OperStatus != windows.IfOperStatusUp {
			continue
		}
		for g := a.FirstGatewayAddress; g != nil; g = g.Next {
			ip := g.Address.IP().To4()
			if ip == nil {
				continue
			}
			var mac [8]byte
			n := uint32(6)
			r, _, _ := pSendARP.Call(uintptr(*(*uint32)(unsafe.Pointer(&ip[0]))), 0, uintptr(unsafe.Pointer(&mac)), uintptr(unsafe.Pointer(&n)))
			if r == 0 && n == 6 {
				out = append(out, net.HardwareAddr(mac[:6]).String())
			}
		}
	}
	return out
}

type netGuard struct {
	cfg *config
	mu  sync.Mutex
	at  time.Time
	ok  bool
}

func (g *netGuard) home() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Since(g.at) > 10*time.Second {
		g.ok = slices.ContainsFunc(gatewayMACs(), func(m string) bool { return slices.Contains(g.cfg.Gateways, m) })
		g.at = time.Now()
	}
	return g.ok
}

// allowed: this PC, or a device in the same subnet of a trusted network.
func (g *netGuard) allowed(remote net.Addr) bool {
	h, _, err := net.SplitHostPort(remote.String())
	ip := net.ParseIP(h)
	if err != nil || ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	if !ip.IsPrivate() || !g.home() {
		return false
	}
	addrs, _ := net.InterfaceAddrs()
	return slices.ContainsFunc(addrs, func(a net.Addr) bool {
		n, ok := a.(*net.IPNet)
		return ok && n.Contains(ip)
	})
}

// localIPs lists the addresses of this PC in the network.
func localIPs() []net.IP {
	var out []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			out = append(out, n.IP.To4())
		}
	}
	slices.SortFunc(out, func(a, b net.IP) int { return slices.Compare(a, b) })
	return out
}

func ipKey() string { return fmt.Sprint(localIPs()) }
