package gitops

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"golang.org/x/crypto/ssh"
)

// Credentials are the contents of a Flux GitRepository secret (DSC-6). They
// live only in memory (GIT-7).
type Credentials struct {
	Username    string
	Password    string // HTTPS password, or SSH key passphrase
	BearerToken string
	CAFile      []byte
	Identity    []byte // SSH private key, PEM
	PublicKey   []byte // SSH public key, authorized_keys format (identity.pub)
	KnownHosts  []byte
}

// AuthorizedKey returns the SSH public key to register with the Git host, in
// authorized_keys format, or "" when there is none. The key is public; it is
// safe to show (WEB-15).
func (c Credentials) AuthorizedKey() string {
	if pub := strings.TrimSpace(string(c.PublicKey)); pub != "" {
		return pub
	}
	if len(c.Identity) == 0 {
		return ""
	}
	var signer ssh.Signer
	var err error
	if c.Password != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(c.Identity, []byte(c.Password))
	} else {
		signer, err = ssh.ParsePrivateKey(c.Identity)
	}
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// CredentialsFromSecret maps a secret's data to Credentials.
func CredentialsFromSecret(data map[string][]byte) Credentials {
	return Credentials{
		Username:    string(data["username"]),
		Password:    string(data["password"]),
		BearerToken: string(data["bearerToken"]),
		CAFile:      data["ca.crt"],
		Identity:    data["identity"],
		PublicKey:   data["identity.pub"],
		KnownHosts:  data["known_hosts"],
	}
}

// authFor picks the transport authentication for a repository URL.
func authFor(rawURL string, c Credentials) (transport.AuthMethod, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid repository URL: %w", err)
	}
	switch u.Scheme {
	case "http", "https":
		switch {
		case c.BearerToken != "":
			return &githttp.TokenAuth{Token: c.BearerToken}, nil
		case c.Password != "":
			user := c.Username
			if user == "" {
				user = "git"
			}
			return &githttp.BasicAuth{Username: user, Password: c.Password}, nil
		}
		return nil, nil
	case "ssh":
		if len(c.Identity) == 0 {
			return nil, errors.New("ssh repository needs an 'identity' key in its secret")
		}
		if len(bytes.TrimSpace(c.KnownHosts)) == 0 {
			return nil, errors.New("ssh repository needs 'known_hosts' in its secret; refusing to trust an unknown host")
		}
		user := "git"
		if u.User != nil && u.User.Username() != "" {
			user = u.User.Username()
		}
		keys, err := gitssh.NewPublicKeys(user, c.Identity, c.Password)
		if err != nil {
			return nil, fmt.Errorf("cannot use ssh identity: %w", err)
		}
		cb, err := knownHostsCallback(c.KnownHosts)
		if err != nil {
			return nil, err
		}
		keys.HostKeyCallback = cb
		return keys, nil
	case "file":
		return nil, nil
	}
	return nil, fmt.Errorf("unsupported repository URL scheme %q", u.Scheme)
}

type knownHost struct {
	patterns []string
	key      ssh.PublicKey
}

// knownHostsCallback verifies host keys against known_hosts content held in
// memory, so nothing from the secret has to be written to disk.
func knownHostsCallback(data []byte) (ssh.HostKeyCallback, error) {
	var entries []knownHost
	rest := data
	for len(bytes.TrimSpace(rest)) > 0 {
		marker, hosts, key, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil {
			return nil, fmt.Errorf("invalid known_hosts: %w", err)
		}
		rest = next
		if marker == "revoked" || marker == "cert-authority" {
			continue
		}
		entries = append(entries, knownHost{patterns: hosts, key: key})
	}
	if len(entries) == 0 {
		return nil, errors.New("known_hosts has no usable entries")
	}
	return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
		host := normalizeHost(hostname)
		for _, e := range entries {
			if !bytes.Equal(e.key.Marshal(), key.Marshal()) {
				continue
			}
			for _, p := range e.patterns {
				if hostMatches(p, host) {
					return nil
				}
			}
		}
		return fmt.Errorf("host key for %s is not in known_hosts", host)
	}, nil
}

// normalizeHost renders host:port the way known_hosts does: bare host for
// port 22, [host]:port otherwise.
func normalizeHost(hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport
	}
	if port == "22" {
		return host
	}
	return "[" + host + "]:" + port
}

func hostMatches(pattern, host string) bool {
	if strings.HasPrefix(pattern, "|1|") { // hashed: |1|salt|hash
		parts := strings.Split(pattern, "|")
		if len(parts) != 4 {
			return false
		}
		salt, err1 := base64.StdEncoding.DecodeString(parts[2])
		want, err2 := base64.StdEncoding.DecodeString(parts[3])
		if err1 != nil || err2 != nil {
			return false
		}
		mac := hmac.New(sha1.New, salt)
		mac.Write([]byte(host))
		return hmac.Equal(mac.Sum(nil), want)
	}
	return pattern == host
}
