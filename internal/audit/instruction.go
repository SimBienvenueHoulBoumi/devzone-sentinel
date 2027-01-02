// Package audit carries signed instructions sent to agents and the audit of received inventories.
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
	// InstructionType is the type of the envelope sent to the agent over the WebSocket link.
	InstructionType = "instruction"
	// ActionInventory asks the agent for the raw inventory of its cluster.
	ActionInventory = "inventory"
	// ActionBootstrap asks the agent to install Argo CD and the chosen base modules (opt-in on the cluster).
	ActionBootstrap = "bootstrap"
	// ActionRemoveModule asks the agent to remove one base module (devzone-agent #37).
	ActionRemoveModule = "remove-module"
	// ActionUpgrade asks the agent to move its own deployment to another version (devzone-agent #222).
	ActionUpgrade = "upgrade"
	// ActionRepair asks the agent for one repair of its closed list (devzone-agent #233).
	ActionRepair = "repair"
	// MaxParams bounds an instruction's params, like the agent does.
	MaxParams = 1024
	// InstructionTTL is how long an instruction remains valid: beyond it, the agent rejects it.
	InstructionTTL = 60 * time.Second
	// InventoryType is the type of the agent's inventory response.
	InventoryType = "inventory"
	// BootstrapType is the type of the agent's answer to a bootstrap instruction.
	BootstrapType = "bootstrap"
	// RemoveModuleType is the type of the agent's answer to a remove-module instruction.
	RemoveModuleType = "remove-module"
	// UpgradeType is the type of the agent's answer to an upgrade instruction.
	UpgradeType = "upgrade"
	// RepairType is the type of the agent's answer to a repair instruction.
	RepairType = "repair"
)

// ErrInvalidInstruction reports a malformed envelope, one signed by another key, or one outside the contract.
var ErrInvalidInstruction = errors.New("invalid instruction")

// ErrExpiredInstruction reports an instruction whose expiration date has passed.
var ErrExpiredInstruction = errors.New("expired instruction")

// Instruction is the unit sent to the agent. The list of actions is closed.
// Dates are UTC RFC 3339 strings: the signature covers exactly these bytes, without re-canonicalization.
type Instruction struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Action    string `json:"action"`
	Nonce     string `json:"nonce"`
	IssuedAt  string `json:"issuedAt"`
	ExpiresAt string `json:"expiresAt"`
	// Params are the action's parameters (bootstrap: "modules=a,b"; remove-module: "module=a"), covered by the signature.
	Params    string `json:"params,omitempty"`
	Signature string `json:"signature"`
}

// ValidAction reports whether action belongs to the closed list of the contract.
func ValidAction(action string) bool {
	switch action {
	case ActionInventory, ActionBootstrap, ActionRemoveModule, ActionUpgrade, ActionRepair, ActionStandby, ActionUpdate, ActionSettings, ActionSupervision:
		return true
	}
	return false
}

// Canonical returns the signed bytes: identifier, action, nonce and both dates, separated by newlines.
// Why a function: the agent must rebuild exactly these bytes to verify the signature.
// Params come last and only when present, so an instruction without params keeps its former signed bytes.
func Canonical(ins Instruction) []byte {
	fields := []string{ins.ID, ins.Action, ins.Nonce, ins.IssuedAt, ins.ExpiresAt}
	if ins.Params != "" {
		fields = append(fields, ins.Params)
	}
	return []byte(strings.Join(fields, "\n"))
}

// Signer holds the platform's Ed25519 private key. The private key is never logged.
type Signer struct {
	priv ed25519.PrivateKey
}

// NewSigner builds a signer from a 32-byte Ed25519 seed.
func NewSigner(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("Ed25519 seed: got %d bytes, want %d", len(seed), ed25519.SeedSize)
	}
	return &Signer{priv: ed25519.NewKeyFromSeed(seed)}, nil
}

// LoadSigner reads the Ed25519 seed encoded in base64url (with or without padding) from a file.
func LoadSigner(path string) (*Signer, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read signing key: %w", err)
	}
	encoded := strings.TrimSpace(string(raw))
	seed, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		seed, err = base64.URLEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, fmt.Errorf("signing key: invalid base64url encoding: %w", err)
	}
	return NewSigner(seed)
}

// PublicKey returns the raw base64url Ed25519 public key, as sent to the agent.
func (s *Signer) PublicKey() string {
	if s == nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(s.priv.Public().(ed25519.PublicKey))
}

// Sign creates a signed instruction with a random identifier and nonce, valid for 60 seconds.
func (s *Signer) Sign(action string, now time.Time) (Instruction, error) {
	return s.SignWithParams(action, "", now)
}

// SignWithParams signs an instruction carrying params: a single line of at most MaxParams bytes.
func (s *Signer) SignWithParams(action, params string, now time.Time) (Instruction, error) {
	if s == nil || len(s.priv) != ed25519.PrivateKeySize {
		return Instruction{}, errors.New("signer not configured")
	}
	if !ValidAction(action) {
		return Instruction{}, fmt.Errorf("action outside contract: %q", action)
	}
	if !validParams(params) {
		return Instruction{}, errors.New("invalid instruction params")
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return Instruction{}, fmt.Errorf("instruction identifier: %w", err)
	}
	var nonceBytes [32]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return Instruction{}, fmt.Errorf("instruction nonce: %w", err)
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
		Params:    params,
	}
	ins.Signature = base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.priv, Canonical(ins)))
	return ins, nil
}

// VerifyInstruction checks a received instruction: type, action, Ed25519 signature, dates and expiration.
// Why reject validity longer than 60 s: even signed, an instruction must not remain usable indefinitely.
func VerifyInstruction(pub ed25519.PublicKey, ins Instruction, now time.Time) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrInvalidInstruction
	}
	if ins.Type != InstructionType || !ValidAction(ins.Action) || ins.ID == "" || ins.Nonce == "" || !validParams(ins.Params) {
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

// validParams bounds params like the agent does: at most MaxParams bytes, on a single line.
func validParams(params string) bool {
	return len(params) <= MaxParams && !strings.ContainsAny(params, "\r\n")
}
