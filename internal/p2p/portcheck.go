package p2p

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"time"
)

// PortStatus is what the settings page shows about reachability. It answers the
// one question an operator has after opening a port on the router: can the
// internet actually reach this node?
type PortStatus struct {
	CheckedAt     string `json:"checked_at"`
	OK            bool   `json:"ok"`
	ListenPort    int    `json:"listen_port"`
	ExternalAddr  string `json:"external_addr"`
	ObservedAddr  string `json:"observed_addr"`
	ObservedMatch bool   `json:"observed_port_matches"`
	InboundTotal  int64  `json:"inbound_total"`
	LastInbound   string `json:"last_inbound"`
	Note          string `json:"note"`
}

// CheckPort asks the DHT how it sees this node and combines that with the
// inbound query counter:
//
//   - a find_node for our own id returns us at the address nodes will dial, so
//     a port equal to listen_port means the NAT mapping preserves ports and the
//     forward is in place;
//   - an inbound query is direct proof that somebody got through.
//
// Both are best-effort: with no peers in the routing table the check answers
// "unknown" rather than "closed", because a node that just started cannot know.
func (n *Node) CheckPort(ctx context.Context) PortStatus {
	st := PortStatus{
		CheckedAt:    time.Now().Format(time.RFC3339),
		ListenPort:   n.cfg.Settings.ListenPortOr(),
		ExternalAddr: n.ExternalAddrString(),
	}
	if _, port, err := net.SplitHostPort(n.listenAddr); err == nil {
		if p, err := strconv.Atoi(port); err == nil && p > 0 {
			st.ListenPort = p
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if observed, ok := n.learnObservedAddr(cctx); ok {
		st.ObservedAddr = observed.String()
		st.ObservedMatch = int(observed.Port()) == st.ListenPort
	}
	st.InboundTotal = n.inbound.Load()
	if last := n.inboundLast.Load(); last > 0 {
		st.LastInbound = time.Unix(0, last).Format(time.RFC3339)
		if last >= time.Now().Add(-15*time.Minute).UnixNano() {
			// Recent inbound traffic is the strongest signal there is, and it
			// does not depend on the routing table containing us.
			st.OK = true
		}
	}
	switch {
	case st.ObservedAddr == "":
		st.Note = "DHT nodes did not report our address yet"
	case st.ObservedMatch:
		st.OK = true
		st.Note = "port forward works"
	default:
		st.Note = "DHT nodes see a different port: the router is remapping, the port forward is missing"
	}
	return st
}

// observedPort parses the port out of an address string, for logs and tests.
func observedPort(addr string) int {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil {
		return 0
	}
	return int(ap.Port())
}
