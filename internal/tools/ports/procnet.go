package ports

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// rawSocket is one parsed line of /proc/net/{tcp,tcp6,udp,udp6}.
type rawSocket struct {
	proto  string
	local  netip.AddrPort
	remote netip.AddrPort
	state  string
	uid    int
	inode  uint64
}

// TCP states as encoded (hex) in /proc/net/tcp. See include/net/tcp_states.h.
var tcpStates = map[string]string{
	"01": "ESTABLISHED", "02": "SYN_SENT", "03": "SYN_RECV", "04": "FIN_WAIT1",
	"05": "FIN_WAIT2", "06": "TIME_WAIT", "07": "CLOSE", "08": "CLOSE_WAIT",
	"09": "LAST_ACK", "0A": "LISTEN", "0B": "CLOSING",
}

// parseProcNet parses the contents of one /proc/net file. proto is the file
// name ("tcp", "udp6", ...).
//
// Example line (fields we use: 1 local, 2 remote, 3 state, 7 uid, 9 inode):
//
//	0: 0100007F:0CEA 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000  0 41377 1 ...
func parseProcNet(proto string, data []byte) ([]rawSocket, error) {
	var out []rawSocket
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Scan() // skip the header line
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		local, err := parseHexAddrPort(f[1])
		if err != nil {
			return nil, fmt.Errorf("%s: local address %q: %w", proto, f[1], err)
		}
		remote, err := parseHexAddrPort(f[2])
		if err != nil {
			return nil, fmt.Errorf("%s: remote address %q: %w", proto, f[2], err)
		}
		uid, _ := strconv.Atoi(f[7])
		inode, _ := strconv.ParseUint(f[9], 10, 64)

		state := tcpStates[f[3]]
		if strings.HasPrefix(proto, "udp") {
			// UDP has no LISTEN state; an unconnected bound socket (07) is
			// the UDP equivalent of a listener.
			state = "UNCONN"
			if f[3] == "01" {
				state = "ESTABLISHED"
			}
		}
		out = append(out, rawSocket{proto: proto, local: local, remote: remote, state: state, uid: uid, inode: inode})
	}
	return out, sc.Err()
}

// parseHexAddrPort decodes "0100007F:0CEA" (IPv4) or a 32-hex-digit IPv6
// address. The kernel prints the address as 32-bit words in host byte order
// (little-endian on amd64/arm64), so each 4-byte group is reversed.
func parseHexAddrPort(s string) (netip.AddrPort, error) {
	addrHex, portHex, ok := strings.Cut(s, ":")
	if !ok {
		return netip.AddrPort{}, fmt.Errorf("missing port")
	}
	port, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	raw, err := hex.DecodeString(addrHex)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, fmt.Errorf("bad address")
	}
	for i := 0; i < len(raw); i += 4 {
		w := binary.LittleEndian.Uint32(raw[i : i+4])
		binary.BigEndian.PutUint32(raw[i:i+4], w)
	}
	addr, _ := netip.AddrFromSlice(raw)
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), nil
}
