package cpclient

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"

	"golang.org/x/crypto/ssh"
)

var errBadHostKey = errors.New("host key: the stored record is not one usable Ed25519 key")

type hostKeyRecord struct {
	PrivateKey  string `json:"private_key"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
}

// HostKey fetches the bastion's one host key from the vault. The private
// key must be Ed25519 and match the record's public key and fingerprint;
// no part of it ever reaches an error or a log.
func (c *Client) HostKey(ctx context.Context) (ssh.Signer, error) {
	var record hostKeyRecord
	if err := c.call(ctx, http.MethodGet, pathHostKey, nil, nil, maxHostKeyReply, &record); err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey([]byte(record.PrivateKey))
	if err != nil {
		return nil, errBadHostKey
	}
	public := signer.PublicKey()
	if public.Type() != ssh.KeyAlgoED25519 {
		return nil, errBadHostKey
	}
	stated, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(record.PublicKey)))
	if err != nil || !bytes.Equal(stated.Marshal(), public.Marshal()) || record.Fingerprint != ssh.FingerprintSHA256(public) {
		return nil, errBadHostKey
	}
	return signer, nil
}
