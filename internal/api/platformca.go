package api

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"os"
)

// WithPlatformCA branche le fichier PEM de l'autorité qui signe le certificat de la plateforme (PLATFORM_CA_FILE).
// Vide ou illisible : aucune autorité publiée, la commande d'installation n'en porte pas (certificats publics).
func (h *Handler) WithPlatformCA(path string) *Handler {
	h.platformCAFile = path
	return h
}

// platformCA relit l'autorité à chaque appel (ConfigMap mise à jour sans redémarrage) : le premier certificat
// d'autorité du fichier, en PEM, et l'empreinte SHA-256 de sa forme DER.
func (h *Handler) platformCA() (pemCert []byte, fingerprint string, ok bool) {
	if h.platformCAFile == "" {
		return nil, "", false
	}
	raw, err := os.ReadFile(h.platformCAFile)
	if err != nil {
		return nil, "", false
	}
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return nil, "", false
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA {
			continue
		}
		sum := sha256.Sum256(cert.Raw)
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), hex.EncodeToString(sum[:]), true
	}
}

// handleAgentCA publie l'autorité de la plateforme (donnée publique) : devzonectl la télécharge et la vérifie
// avec l'empreinte de la commande d'installation, affichée dans la console à un administrateur connecté.
func (h *Handler) handleAgentCA(w http.ResponseWriter, r *http.Request) {
	if !h.allowAgent(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	cert, _, ok := h.platformCA()
	if !ok {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(cert)
}
