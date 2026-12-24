package p2p

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// DefaultSTUNServers are the public STUN servers used to learn how the
// internet sees this node. They are only consulted when the operator did not
// spell out p2p.external_addr, and by the port check — the same thing every
// torrent client does to show "external IP:port" in its settings.
var DefaultSTUNServers = []string{
	"stun.l.google.com:19302",
	"stun.cloudflare.com:3478",
	"stun1.l.google.com:19302",
}

const (
	stunBindingRequest  = 0x0001
	stunBindingResponse = 0x0101
	stunMagicCookie     = 0x2112A442
	stunAttrMapped      = 0x0001
	stunAttrXorMapped   = 0x0020
)

// stunMapped asks one STUN server for the address it saw the request come
// from. This is the NAT mapping as an independent third party sees it: if the
// port differs from p2p.listen_port, the router is remapping and nobody can
// reach the node without an explicit forward.
func stunMapped(ctx context.Context, server string) (netip.AddrPort, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp4", server)
	if err != nil {
		return netip.AddrPort{}, err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	}

	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:2], stunBindingRequest)
	binary.BigEndian.PutUint32(req[4:8], stunMagicCookie)
	if _, err := rand.Read(req[8:20]); err != nil {
		return netip.AddrPort{}, err
	}
	if _, err := conn.Write(req); err != nil {
		return netip.AddrPort{}, err
	}
	buf := make([]byte, 1500)
	for {
		n, err := conn.Read(buf)
		if err != nil {
			return netip.AddrPort{}, err
		}
		addr, err := parseSTUNResponse(buf[:n], req[8:20])
		if err == nil {
			return addr, nil
		}
		if !errors.Is(err, errNotOurSTUNResponse) {
			return netip.AddrPort{}, err
		}
		// A stray datagram on the socket: keep waiting for ours.
	}
}

var errNotOurSTUNResponse = errors.New("not a response to our STUN request")

func parseSTUNResponse(b, transactionID []byte) (netip.AddrPort, error) {
	if len(b) < 20 {
		return netip.AddrPort{}, errNotOurSTUNResponse
	}
	if binary.BigEndian.Uint16(b[0:2]) != stunBindingResponse {
		return netip.AddrPort{}, errNotOurSTUNResponse
	}
	if binary.BigEndian.Uint32(b[4:8]) != stunMagicCookie {
		return netip.AddrPort{}, errNotOurSTUNResponse
	}
	if string(b[8:20]) != string(transactionID) {
		return netip.AddrPort{}, errNotOurSTUNResponse
	}
	msgLen := int(binary.BigEndian.Uint16(b[2:4]))
	end := 20 + msgLen
	if end > len(b) {
		return netip.AddrPort{}, errors.New("stun: truncated response")
	}
	var mapped, xorMapped netip.AddrPort
	for off := 20; off+4 <= end; {
		attrType := binary.BigEndian.Uint16(b[off : off+2])
		attrLen := int(binary.BigEndian.Uint16(b[off+2 : off+4]))
		val := b[off+4:]
		if len(val) < attrLen {
			break
		}
		val = val[:attrLen]
		off += 4 + attrLen
		if rem := off % 4; rem != 0 {
			off += 4 - rem
		}
		if attrLen < 4 {
			continue
		}
		family := val[1]
		port := binary.BigEndian.Uint16(val[2:4])
		switch {
		case attrType == stunAttrXorMapped && family == 0x01 && attrLen >= 8:
			port ^= uint16(stunMagicCookie >> 16)
			var ip [4]byte
			cookie := make([]byte, 4)
			binary.BigEndian.PutUint32(cookie, stunMagicCookie)
			for i := 0; i < 4; i++ {
				ip[i] = val[4+i] ^ cookie[i]
			}
			xorMapped = netip.AddrPortFrom(netip.AddrFrom4(ip), port)
		case attrType == stunAttrMapped && family == 0x01 && attrLen >= 8:
			var ip [4]byte
			copy(ip[:], val[4:8])
			mapped = netip.AddrPortFrom(netip.AddrFrom4(ip), port)
		}
	}
	switch {
	case xorMapped.IsValid():
		return xorMapped, nil
	case mapped.IsValid():
		return mapped, nil
	}
	return netip.AddrPort{}, errors.New("stun: response carries no mapped address")
}

// ExternalAddr discovers this node's public address:port via the public STUN
// servers. It is best-effort and time-boxed — a node that cannot reach any of
// them still works, it just cannot be the most attractive DHT citizen (its
// node id will not satisfy BEP 42 for remote nodes).
func ExternalAddr(ctx context.Context, servers []string) (netip.AddrPort, error) {
	if len(servers) == 0 {
		servers = DefaultSTUNServers
	}
	var errs []string
	for _, s := range servers {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		addr, err := stunMapped(sctx, s)
		cancel()
		if err == nil {
			return addr, nil
		}
		errs = append(errs, s+": "+err.Error())
	}
	return netip.AddrPort{}, fmt.Errorf("stun: %s", strings.Join(errs, "; "))
}
