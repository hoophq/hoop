package sshproxy

import (
	"crypto/ed25519"
	"crypto/rsa"
	"encoding/pem"
	"fmt"

	"golang.org/x/crypto/ssh"
)

// minRSAHostKeyBits is the smallest RSA host key the proxy accepts. Go refuses
// to sign with RSA keys under 1024 bits, and FIPS 186-5 requires 2048.
const minRSAHostKeyBits = 2048

func EncodePrivateKeyToOpenSSH(privateKey ed25519.PrivateKey) ([]byte, error) {
	block, err := ssh.MarshalPrivateKey(privateKey, "")
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(block), nil
}

func decodeOpenSSHPrivateKey(pemBytes []byte) (any, error) {
	privateKey, err := ssh.ParseRawPrivateKey(pemBytes)
	if err != nil {
		return nil, err
	}
	if key, ok := privateKey.(*rsa.PrivateKey); ok && key.N.BitLen() < minRSAHostKeyBits {
		return nil, fmt.Errorf("RSA key has %d bits, the minimum is %d", key.N.BitLen(), minRSAHostKeyBits)
	}
	return privateKey, nil
}
