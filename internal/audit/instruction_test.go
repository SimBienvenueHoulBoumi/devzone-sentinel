package audit

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSignAndVerifyInstruction(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	signer, err := NewSigner(seed)
	if err != nil {
		t.Fatalf("NewSigner : %v", err)
	}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ins, err := signer.Sign(ActionInventory, now)
	if err != nil {
		t.Fatalf("Sign : %v", err)
	}
	if ins.Type != InstructionType || ins.Action != ActionInventory || ins.ID == "" || ins.Nonce == "" {
		t.Fatalf("instruction incomplète : %+v", ins)
	}
	if ins.IssuedAt != "2026-12-20T12:00:00Z" || ins.ExpiresAt != "2026-12-20T12:01:00Z" {
		t.Fatalf("dates inattendues : %q / %q", ins.IssuedAt, ins.ExpiresAt)
	}
	pubEncoded, err := base64.RawURLEncoding.DecodeString(signer.PublicKey())
	if err != nil || len(pubEncoded) != ed25519.PublicKeySize {
		t.Fatalf("clé publique invalide : %q (%v)", signer.PublicKey(), err)
	}
	pub := ed25519.PublicKey(pubEncoded)
	if err := VerifyInstruction(pub, ins, now.Add(30*time.Second)); err != nil {
		t.Fatalf("VerifyInstruction valide : %v", err)
	}
	if err := VerifyInstruction(pub, ins, now.Add(InstructionTTL)); err == nil {
		t.Fatal("instruction acceptée une fois expirée")
	}

	tampered := ins
	tampered.Action = "apply-gitops"
	if err := VerifyInstruction(pub, tampered, now); !errors.Is(err, ErrInvalidInstruction) {
		t.Fatalf("action altérée : %v, attendu ErrInvalidInstruction", err)
	}
	tampered = ins
	tampered.Nonce = "autre"
	if err := VerifyInstruction(pub, tampered, now); !errors.Is(err, ErrInvalidInstruction) {
		t.Fatalf("nonce altéré : %v, attendu ErrInvalidInstruction", err)
	}
	tampered = ins
	tampered.Signature = base64.RawURLEncoding.EncodeToString(make([]byte, ed25519.SignatureSize))
	if err := VerifyInstruction(pub, tampered, now); !errors.Is(err, ErrInvalidInstruction) {
		t.Fatalf("signature altérée : %v, attendu ErrInvalidInstruction", err)
	}
	otherPub, _, _ := ed25519.GenerateKey(nil)
	if err := VerifyInstruction(otherPub, ins, now); !errors.Is(err, ErrInvalidInstruction) {
		t.Fatalf("autre clé : %v, attendu ErrInvalidInstruction", err)
	}
}

func TestVerifyInstructionRejectsLongTTLAndExpired(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey : %v", err)
	}
	issued := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ins := Instruction{
		Type:      InstructionType,
		ID:        "id",
		Action:    ActionInventory,
		Nonce:     "nonce",
		IssuedAt:  issued.Format(time.RFC3339Nano),
		ExpiresAt: issued.Add(2 * InstructionTTL).Format(time.RFC3339Nano),
	}
	ins.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, Canonical(ins)))
	if err := VerifyInstruction(pub, ins, issued); !errors.Is(err, ErrInvalidInstruction) {
		t.Fatalf("validité > 60 s : %v, attendu ErrInvalidInstruction", err)
	}

	ins.ExpiresAt = issued.Add(InstructionTTL).Format(time.RFC3339Nano)
	ins.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, Canonical(ins)))
	if err := VerifyInstruction(pub, ins, issued.Add(InstructionTTL+time.Second)); !errors.Is(err, ErrExpiredInstruction) {
		t.Fatalf("instruction expirée : %v, attendu ErrExpiredInstruction", err)
	}
}

func TestLoadSigner(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	seed[0] = 42
	dir := t.TempDir()
	path := filepath.Join(dir, "signing-key")
	if err := os.WriteFile(path, []byte(base64.RawURLEncoding.EncodeToString(seed)+"\n"), 0o600); err != nil {
		t.Fatalf("écriture : %v", err)
	}
	signer, err := LoadSigner(path)
	if err != nil {
		t.Fatalf("LoadSigner : %v", err)
	}
	want := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if signer.PublicKey() != base64.RawURLEncoding.EncodeToString(want) {
		t.Fatalf("clé publique dérivée inattendue : %q", signer.PublicKey())
	}

	if _, err := NewSigner(make([]byte, 31)); err == nil {
		t.Fatal("graine de 31 octets acceptée")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte(strings.Repeat("!", 44)), 0o600); err != nil {
		t.Fatalf("écriture : %v", err)
	}
	if _, err := LoadSigner(bad); err == nil {
		t.Fatal("encodage invalide accepté")
	}
	if _, err := LoadSigner(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("fichier absent accepté")
	}
}
