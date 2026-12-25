package p2p

import (
	"encoding/binary"
	"net/netip"
	"testing"
)

// stunTestResponse builds a binding response the way a server does: header
// with the magic cookie and our transaction id, then one attribute.
func stunTestResponse(txid []byte, attrType uint16, xor bool, ip [4]byte, port uint16) []byte {
	val := make([]byte, 8)
	val[0] = 0
	val[1] = 0x01 // IPv4
	binary.BigEndian.PutUint16(val[2:4], port)
	if xor {
		binary.BigEndian.PutUint16(val[2:4], port^uint16(stunMagicCookie>>16))
		cookie := make([]byte, 4)
		binary.BigEndian.PutUint32(cookie, stunMagicCookie)
		for i := 0; i < 4; i++ {
			val[4+i] = ip[i] ^ cookie[i]
		}
	} else {
		copy(val[4:8], ip[:])
	}
	msg := make([]byte, 20, 20+4+len(val))
	binary.BigEndian.PutUint16(msg[0:2], stunBindingResponse)
	binary.BigEndian.PutUint16(msg[2:4], uint16(4+len(val)))
	binary.BigEndian.PutUint32(msg[4:8], stunMagicCookie)
	copy(msg[8:20], txid)
	msg = append(msg, byte(attrType>>8), byte(attrType))
	msg = append(msg, 0, byte(len(val)))
	msg = append(msg, val...)
	return msg
}

func TestParseSTUNXorMapped(t *testing.T) {
	txid := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	want := netip.AddrPortFrom(netip.AddrFrom4([4]byte{203, 0, 113, 7}), 45678)
	msg := stunTestResponse(txid, stunAttrXorMapped, true, [4]byte{203, 0, 113, 7}, 45678)
	got, err := parseSTUNResponse(msg, txid)
	if err != nil {
		t.Fatalf("parseSTUNResponse: %v", err)
	}
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestParseSTUNMapped(t *testing.T) {
	txid := []byte{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2}
	msg := stunTestResponse(txid, stunAttrMapped, false, [4]byte{198, 51, 100, 20}, 6881)
	got, err := parseSTUNResponse(msg, txid)
	if err != nil {
		t.Fatalf("parseSTUNResponse: %v", err)
	}
	if got.Port() != 6881 || got.Addr().String() != "198.51.100.20" {
		t.Fatalf("got %v, want 198.51.100.20:6881", got)
	}
}

// A datagram that is not the answer to our own request must be recognised as
// foreign so the caller keeps waiting on the socket instead of failing.
func TestParseSTUNForeignResponse(t *testing.T) {
	txid := []byte{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1}
	msg := stunTestResponse(txid, stunAttrXorMapped, true, [4]byte{203, 0, 113, 7}, 1234)
	if _, err := parseSTUNResponse(msg, []byte{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2}); err != errNotOurSTUNResponse {
		t.Fatalf("err = %v, want errNotOurSTUNResponse", err)
	}
	if _, err := parseSTUNResponse([]byte("short"), txid); err != errNotOurSTUNResponse {
		t.Fatalf("short datagram: err = %v, want errNotOurSTUNResponse", err)
	}
	req := make([]byte, 20)
	binary.BigEndian.PutUint16(req[0:2], stunBindingRequest)
	binary.BigEndian.PutUint32(req[4:8], stunMagicCookie)
	copy(req[8:20], txid)
	if _, err := parseSTUNResponse(req, txid); err != errNotOurSTUNResponse {
		t.Fatalf("a request is not a response: err = %v", err)
	}
}

func TestParseSTUNTruncated(t *testing.T) {
	txid := []byte{4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4, 4}
	msg := stunTestResponse(txid, stunAttrXorMapped, true, [4]byte{203, 0, 113, 7}, 1234)
	// Claim a longer body than the datagram carries.
	binary.BigEndian.PutUint16(msg[2:4], 500)
	if _, err := parseSTUNResponse(msg, txid); err == nil || err == errNotOurSTUNResponse {
		t.Fatalf("err = %v, want a truncation error", err)
	}
}

func TestParseSTUNNoAddress(t *testing.T) {
	txid := []byte{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5}
	// A response with only SOFTWARE (0x8022) carries no address at all.
	val := []byte("jacorange")
	msg := make([]byte, 20)
	binary.BigEndian.PutUint16(msg[0:2], stunBindingResponse)
	binary.BigEndian.PutUint16(msg[2:4], uint16(4+len(val)))
	binary.BigEndian.PutUint32(msg[4:8], stunMagicCookie)
	copy(msg[8:20], txid)
	msg = append(msg, 0x80, 0x22, 0, byte(len(val)))
	msg = append(msg, val...)
	if _, err := parseSTUNResponse(msg, txid); err == nil {
		t.Fatal("a response without a mapped address must be an error")
	}
}

func TestObservedPort(t *testing.T) {
	if got := observedPort("203.0.113.5:6881"); got != 6881 {
		t.Errorf("observedPort = %d, want 6881", got)
	}
	if got := observedPort("garbage"); got != 0 {
		t.Errorf("observedPort(garbage) = %d, want 0", got)
	}
}
