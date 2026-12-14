package ssh

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"math/big"
	"strings"
)

// KeyInfo is what tw shows about a public key: never the key itself.
type KeyInfo struct {
	Type        string // ssh-keygen's short name: ED25519, RSA, ECDSA, ED25519-SK, RSA-CERT, ...
	Bits        int    // 0 when unknown
	Fingerprint string // "SHA256:..." as ssh-keygen -l prints it
}

// keyTypes are the algorithm names that start a key in a .pub file or an
// authorized_keys line (sshd(8) "AUTHORIZED_KEYS FILE FORMAT").
var keyTypes = map[string]bool{
	"ssh-ed25519": true, "ssh-rsa": true, "ssh-dss": true,
	"ecdsa-sha2-nistp256": true, "ecdsa-sha2-nistp384": true, "ecdsa-sha2-nistp521": true,
	"sk-ssh-ed25519@openssh.com": true, "sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// isKeyType reports whether s names a key algorithm, certificates included
// ("ssh-ed25519-cert-v01@openssh.com").
func isKeyType(s string) bool {
	if base, ok := strings.CutSuffix(s, "-cert-v01@openssh.com"); ok {
		return keyTypes[base] || keyTypes[base+"@openssh.com"]
	}
	return keyTypes[s]
}

// ParsePublicKey reads "type base64 [comment]" (one line of a .pub file
// or the key part of an authorized_keys line). The decoded key is only used
// to compute the fingerprint, type and size; it is not kept.
func ParsePublicKey(line string) (KeyInfo, string, error) {
	fields := strings.Fields(line)
	if len(fields) < 2 || !isKeyType(fields[0]) {
		return KeyInfo{}, "", errors.New("not a public key")
	}
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil {
		return KeyInfo{}, "", errors.New("public key is not valid base64")
	}
	info, err := keyInfo(blob)
	if err != nil {
		return KeyInfo{}, "", err
	}
	return info, strings.Join(fields[2:], " "), nil
}

// keyInfo computes type, size and fingerprint from a key in SSH wire format
// (RFC 4253 §6.6): a list of length-prefixed strings, the first being the
// algorithm name.
func keyInfo(blob []byte) (KeyInfo, error) {
	algo, rest, ok := readString(blob)
	if !ok {
		return KeyInfo{}, errors.New("public key is damaged")
	}
	sum := sha256.Sum256(blob)
	info := KeyInfo{Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])}

	name := string(algo)
	base, cert := strings.CutSuffix(name, "-cert-v01@openssh.com")
	if cert {
		// A certificate's fields start with a nonce, then the key's own fields.
		_, rest, _ = readString(rest)
	}
	switch {
	case base == "ssh-ed25519":
		info.Type, info.Bits = "ED25519", 256
	case base == "sk-ssh-ed25519@openssh.com" || base == "sk-ssh-ed25519":
		info.Type, info.Bits = "ED25519-SK", 256
	case base == "sk-ecdsa-sha2-nistp256@openssh.com" || base == "sk-ecdsa-sha2-nistp256":
		info.Type, info.Bits = "ECDSA-SK", 256
	case strings.HasPrefix(base, "ecdsa-sha2-nistp"):
		info.Type = "ECDSA"
		info.Bits = map[string]int{"256": 256, "384": 384, "521": 521}[strings.TrimPrefix(base, "ecdsa-sha2-nistp")]
	case base == "ssh-rsa":
		// RSA: exponent e, then modulus n; the size is n's bit length.
		info.Type = "RSA"
		if _, r, ok := readString(rest); ok {
			if n, _, ok := readString(r); ok {
				info.Bits = new(big.Int).SetBytes(n).BitLen()
			}
		}
	case base == "ssh-dss":
		// DSA: p, q, g, y; the size is p's bit length.
		info.Type = "DSA"
		if p, _, ok := readString(rest); ok {
			info.Bits = new(big.Int).SetBytes(p).BitLen()
		}
	default:
		info.Type = strings.ToUpper(name)
	}
	if cert {
		info.Type += "-CERT"
	}
	return info, nil
}

// readString reads one length-prefixed string of the SSH wire format.
func readString(b []byte) (s, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, b, false
	}
	n := binary.BigEndian.Uint32(b)
	if int64(n) > int64(len(b)-4) {
		return nil, b, false
	}
	return b[4 : 4+n], b[4+n:], true
}

// privateKeyKind recognizes a private key file by its first line, which
// every format starts with. It returns "" for anything else.
func privateKeyKind(data []byte) string {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	first = bytes.TrimSpace(first)
	switch string(first) {
	case "-----BEGIN OPENSSH PRIVATE KEY-----":
		return "openssh"
	case "-----BEGIN RSA PRIVATE KEY-----":
		return "RSA"
	case "-----BEGIN EC PRIVATE KEY-----":
		return "ECDSA"
	case "-----BEGIN DSA PRIVATE KEY-----":
		return "DSA"
	case "-----BEGIN PRIVATE KEY-----", "-----BEGIN ENCRYPTED PRIVATE KEY-----":
		return "pkcs8"
	}
	return ""
}

// openSSHPublic reads the public key that the OpenSSH private key format
// stores unencrypted in its header (PROTOCOL.key in OpenSSH's sources):
// "openssh-key-v1\0", cipher, kdf, kdf options, number of keys, then the
// first public key. It is used only for a private key without a .pub file
// next to it. Nothing secret is read: the private part, after the public
// key, is not touched.
func openSSHPublic(data []byte) (KeyInfo, bool) {
	text := string(data)
	start := strings.Index(text, "-----BEGIN OPENSSH PRIVATE KEY-----")
	end := strings.Index(text, "-----END OPENSSH PRIVATE KEY-----")
	if start < 0 || end < start {
		return KeyInfo{}, false
	}
	body := strings.Join(strings.Fields(text[start+len("-----BEGIN OPENSSH PRIVATE KEY-----"):end]), "")
	raw, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return KeyInfo{}, false
	}
	const magic = "openssh-key-v1\x00"
	if !bytes.HasPrefix(raw, []byte(magic)) {
		return KeyInfo{}, false
	}
	rest := raw[len(magic):]
	for range 3 { // cipher name, kdf name, kdf options
		var ok bool
		if _, rest, ok = readString(rest); !ok {
			return KeyInfo{}, false
		}
	}
	if len(rest) < 4 || binary.BigEndian.Uint32(rest) < 1 {
		return KeyInfo{}, false
	}
	pub, _, ok := readString(rest[4:])
	if !ok {
		return KeyInfo{}, false
	}
	info, err := keyInfo(pub)
	return info, err == nil
}

// AuthorizedKey is one entry of ~/.ssh/authorized_keys.
type AuthorizedKey struct {
	Line        int      `json:"line"`
	Type        string   `json:"type"`
	Bits        int      `json:"bits,omitempty"`
	Fingerprint string   `json:"fingerprint"`
	Comment     string   `json:"comment,omitempty"`
	Options     []string `json:"options,omitempty"`      // e.g. from="10.0.0.0/8", command="/usr/bin/backup", no-pty
	DuplicateOf int      `json:"duplicate_of,omitempty"` // line of an earlier entry with the same key
}

// ParseAuthorizedKeys reads an authorized_keys file. Lines that are not
// keys are returned by number in bad (sshd ignores them too).
func ParseAuthorizedKeys(data string) (keys []AuthorizedKey, bad []int) {
	firstLine := map[string]int{} // fingerprint -> line of its first entry
	for i, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var opts []string
		keyPart := line
		if first := strings.Fields(line)[0]; !isKeyType(first) {
			// Options come first: a comma-separated list that may contain
			// quoted strings with commas and spaces (command="a, b").
			var rest string
			opts, rest = splitOptions(line)
			keyPart = strings.TrimSpace(rest)
		}
		info, comment, err := ParsePublicKey(keyPart)
		if err != nil {
			bad = append(bad, i+1)
			continue
		}
		k := AuthorizedKey{Line: i + 1, Type: info.Type, Bits: info.Bits, Fingerprint: info.Fingerprint, Comment: comment, Options: opts}
		if prev, ok := firstLine[info.Fingerprint]; ok {
			k.DuplicateOf = prev
		} else {
			firstLine[info.Fingerprint] = k.Line
		}
		keys = append(keys, k)
	}
	return keys, bad
}

// splitOptions splits the options field at its commas, up to the first
// space or tab outside double quotes, and returns the options and the rest
// of the line.
func splitOptions(line string) ([]string, string) {
	var opts []string
	inQuote := false
	start := 0
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && inQuote && i+1 < len(line):
			i++ // an escaped character inside quotes, e.g. \"
		case c == '"':
			inQuote = !inQuote
		case c == ',' && !inQuote:
			opts = append(opts, line[start:i])
			start = i + 1
		case (c == ' ' || c == '\t') && !inQuote:
			return append(opts, line[start:i]), line[i:]
		}
	}
	return append(opts, line[start:]), ""
}
