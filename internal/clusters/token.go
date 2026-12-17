package clusters

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// tokenBytes est la taille d'un jeton, avant encodage : 32 octets aléatoires, soit 256 bits d'entropie.
const tokenBytes = 32

// newToken crée un jeton aléatoire, encodé en base64url sans remplissage.
// Pourquoi crypto/rand : un jeton prévisible permettrait à n'importe qui de se faire passer pour un agent.
func newToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("génération du jeton: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// newID crée un identifiant non secret (enregistrement, cluster) à partir de 12 octets aléatoires.
func newID() (string, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("génération de l'identifiant: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// hashToken renvoie l'empreinte SHA-256 (hexadécimal) d'un jeton. Seule cette empreinte est stockée.
// Pourquoi SHA-256 et non un hachage de mot de passe : le jeton a déjà 256 bits d'entropie, il n'est pas devinable.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
