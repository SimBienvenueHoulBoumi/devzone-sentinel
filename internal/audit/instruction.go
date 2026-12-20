// Package audit porte les instructions signées envoyées aux agents et l'audit des inventaires reçus.
package audit

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	// InstructionType est le type de l'enveloppe envoyée à l'agent sur la liaison WebSocket.
	InstructionType = "instruction"
	// ActionInventory demande à l'agent l'inventaire brut de son cluster.
	ActionInventory = "inventory"
	// InstructionTTL est la durée de validité d'une instruction : au-delà, l'agent la refuse.
	InstructionTTL = 60 * time.Second
	// InventoryType est le type de la réponse d'inventaire de l'agent.
	InventoryType = "inventory"
)

// ErrInvalidInstruction signale une enveloppe mal formée, signée par une autre clé ou hors du contrat.
var ErrInvalidInstruction = errors.New("instruction invalide")

// ErrExpiredInstruction signale une instruction dont la date d'expiration est passée.
var ErrExpiredInstruction = errors.New("instruction expirée")

// Instruction est l'unité envoyée à l'agent. La liste des actions est fermée.
// Les dates sont des chaînes RFC 3339 UTC : la signature porte exactement ces octets, sans recanonicalisation.
type Instruction struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Action    string `json:"action"`
	Nonce     string `json:"nonce"`
	IssuedAt  string `json:"issuedAt"`
	ExpiresAt string `json:"expiresAt"`
	Signature string `json:"signature"`
}

// ValidAction indique si l'action appartient à la liste fermée du contrat.
func ValidAction(action string) bool {
	return action == ActionInventory
}

// Canonical renvoie les octets signés : identifiant, action, nonce et les deux dates, séparés par un saut de ligne.
// Pourquoi une fonction : l'agent doit reconstruire exactement ces octets pour vérifier la signature.
func Canonical(ins Instruction) []byte {
	return []byte(strings.Join([]string{ins.ID, ins.Action, ins.Nonce, ins.IssuedAt, ins.ExpiresAt}, "\n"))
}

// Signer détient la clé privée Ed25519 de la plateforme. La clé privée n'est jamais journalisée.
type Signer struct {
	priv ed25519.PrivateKey
}

// NewSigner construit un signer depuis une graine Ed25519 de 32 octets.
func NewSigner(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("graine Ed25519 : %d octets, attendu %d", len(seed), ed25519.SeedSize)
	}
	return &Signer{priv: ed25519.NewKeyFromSeed(seed)}, nil
}

// LoadSigner lit la graine Ed25519 encodée en base64url (sans ou avec remplissage) depuis un fichier.
func LoadSigner(path string) (*Signer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lecture de la clé de signature : %w", err)
	}
	encoded := strings.TrimSpace(string(raw))
	seed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		seed, err = base64.URLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("clé de signature : encodage base64url invalide: %w", err)
	}
	return NewSigner(seed)
}

// PublicKey renvoie la clé publique Ed25519 en base64url brut, telle qu'envoyée à l'agent.
func (s *Signer) PublicKey() string {
	if s == nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(s.priv.Public().(ed25519.PublicKey))
}

// Sign fabrique une instruction signée, avec un identifiant et un nonce aléatoires et une expiration de 60 s.
func (s *Signer) Sign(action string, now time.Time) (Instruction, error) {
	if s == nil || len(s.priv) != ed25519.PrivateKeySize {
		return Instruction{}, errors.New("signer non configuré")
	}
	if !ValidAction(action) {
		return Instruction{}, fmt.Errorf("action hors contrat: %q", action)
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return Instruction{}, fmt.Errorf("identifiant d'instruction: %w", err)
	}
	var nonceBytes [32]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return Instruction{}, fmt.Errorf("nonce d'instruction: %w", err)
	}
	issued := now.UTC()
	expires := issued.Add(InstructionTTL)
	ins := Instruction{
		Type:      InstructionType,
		ID:        hex.EncodeToString(idBytes[:]),
		Action:    action,
		Nonce:     base64.RawURLEncoding.EncodeToString(nonceBytes[:]),
		IssuedAt:  issued.Format(time.RFC3339Nano),
		ExpiresAt: expires.Format(time.RFC3339Nano),
	}
	ins.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.priv, Canonical(ins)))
	return ins, nil
}

// VerifyInstruction contrôle une instruction reçue : type, action, signature Ed25519, dates et expiration.
// Pourquoi refuser une validité supérieure à 60 s : même signée, une instruction ne doit pas rester utilisable indéfiniment.
func VerifyInstruction(pub ed25519.PublicKey, ins Instruction, now time.Time) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrInvalidInstruction
	}
	if ins.Type != InstructionType || !ValidAction(ins.Action) || ins.ID == "" || ins.Nonce == "" {
		return ErrInvalidInstruction
	}
	sig, err := base64.RawURLEncoding.DecodeString(ins.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return ErrInvalidInstruction
	}
	if !ed25519.Verify(pub, Canonical(ins), sig) {
		return ErrInvalidInstruction
	}
	issuedAt, err := time.Parse(time.RFC3339Nano, ins.IssuedAt)
	if err != nil {
		return ErrInvalidInstruction
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, ins.ExpiresAt)
	if err != nil {
		return ErrInvalidInstruction
	}
	if !expiresAt.After(issuedAt) || expiresAt.Sub(issuedAt) > InstructionTTL {
		return ErrInvalidInstruction
	}
	if !now.Before(expiresAt) {
		return ErrExpiredInstruction
	}
	return nil
}
