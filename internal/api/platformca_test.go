package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeCA écrit dans un fichier une feuille puis une autorité (ordre d'un tls.crt), renvoie le chemin et
// l'empreinte attendue de l'autorité.
func writeCA(t *testing.T) (string, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mk := func(isCA bool, n int64) []byte {
		tpl := &x509.Certificate{SerialNumber: big.NewInt(n), Subject: pkix.Name{CommonName: "devzone test"},
			NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: isCA, BasicConstraintsValid: true}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return der
	}
	leaf, ca := mk(false, 1), mk(true, 2)
	path := filepath.Join(t.TempDir(), "devzone-ca.crt")
	body := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca})...)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ca)
	return path, hex.EncodeToString(sum[:])
}

func TestTheInstallCommandPinsThePlatformCA(t *testing.T) {
	env := newClusterEnv(t)
	path, fp := writeCA(t)
	env.h.WithPlatformCA(path)
	rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"lab-1","environment":"dev"}`, "superadmin", "")
	out := decodeBody(t, rec)
	want := "devzonectl agent install --platform " + testPlatformURL + " --token " + out["token"].(string) + " --allow-bootstrap --ca-sha256 " + fp
	if out["command"] != want {
		t.Fatalf("command %q, want %q", out["command"], want)
	}
	ca := env.do(http.MethodGet, "/api/agents/ca.crt", "", "", "")
	block, _ := pem.Decode(ca.Body.Bytes())
	if ca.Code != http.StatusOK || block == nil {
		t.Fatalf("GET /api/agents/ca.crt: %d %q", ca.Code, ca.Body.String())
	}
	if sum := sha256.Sum256(block.Bytes); hex.EncodeToString(sum[:]) != fp {
		t.Error("published certificate does not match the pin of the command")
	}
	if post := env.do(http.MethodPost, "/api/agents/ca.crt", "", "", ""); post.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", post.Code)
	}
}

func TestWithoutAPrivateCATheCommandIsUnchanged(t *testing.T) {
	for name, path := range map[string]string{"unset": "", "missing": filepath.Join(t.TempDir(), "none.crt")} {
		env := newClusterEnv(t)
		env.h.WithPlatformCA(path)
		rec := env.do(http.MethodPost, "/api/clusters/registrations", `{"name":"lab-1","environment":"dev"}`, "superadmin", "")
		if cmd := decodeBody(t, rec)["command"].(string); strings.Contains(cmd, "--ca-sha256") {
			t.Errorf("%s: %q", name, cmd)
		}
		if ca := env.do(http.MethodGet, "/api/agents/ca.crt", "", "", ""); ca.Code != http.StatusNotFound {
			t.Errorf("%s: GET /api/agents/ca.crt = %d, want 404", name, ca.Code)
		}
	}
}
