package settings

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/deploy"
)

// cause catégorise l'échec d'une vérification pour choisir un message utile à l'utilisateur.
type cause int

const (
	causeOther cause = iota
	causeTLS
	causeDNS
	causeTimeout
	causeAuth
	causeForbidden
	causeNotFound
)

// Messages affichés à l'utilisateur. Ils ne contiennent aucun détail interne : le détail reste dans les journaux.
const (
	msgTLS        = "Certificat non reconnu : l'autorité de la plateforme n'est pas installée dans la console."
	msgDNS        = "Nom d'hôte introuvable depuis le cluster."
	msgTimeout    = "Pas de réponse dans le délai (5 s)."
	msgAuth       = "Accès refusé par le service : vérifier le jeton."
	msgArgoDroit  = "Droits insuffisants pour lire les ApplicationSet."
	msgArgoAbsent = "Socle de déploiement non installé (ApplicationSet « applications » absente)."
	msgOther      = "Service injoignable."
)

// classifyError range une erreur dans une cause.
// Pourquoi errors.As et errors.Is : le type porte la nature de l'échec, alors que le texte change avec les versions des bibliothèques.
func classifyError(err error) cause {
	if err == nil {
		return causeOther
	}
	var netErr net.Error
	var dnsErr *net.DNSError
	var statusErr *deploy.StatusError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return causeTimeout
	case isTLSError(err):
		return causeTLS
	case errors.As(err, &dnsErr) && !dnsErr.IsTimeout:
		return causeDNS
	case errors.As(err, &netErr) && netErr.Timeout():
		return causeTimeout
	case apierrors.IsForbidden(err):
		return causeForbidden
	case apierrors.IsNotFound(err):
		return causeNotFound
	case apierrors.IsUnauthorized(err):
		return causeAuth
	case errors.As(err, &statusErr):
		return causeFromStatus(statusErr.Code)
	}
	return causeOther
}

// isTLSError reconnaît un certificat refusé : autorité inconnue, certificat invalide, nom ne correspondant pas.
func isTLSError(err error) bool {
	var unknownAuth x509.UnknownAuthorityError
	var invalid x509.CertificateInvalidError
	var hostname x509.HostnameError
	var verif *tls.CertificateVerificationError
	return errors.As(err, &unknownAuth) ||
		errors.As(err, &invalid) ||
		errors.As(err, &hostname) ||
		errors.As(err, &verif)
}

// causeFromStatus classe un statut HTTP de réponse en échec : 401 et 403 signifient un jeton refusé.
func causeFromStatus(code int) cause {
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		return causeAuth
	}
	return causeOther
}

// causeMessage renvoie le message du tableau de conception pour une cause, hors cas propres à Argo CD.
func causeMessage(c cause) string {
	switch c {
	case causeTLS:
		return msgTLS
	case causeDNS:
		return msgDNS
	case causeTimeout:
		return msgTimeout
	case causeAuth:
		return msgAuth
	default:
		return msgOther
	}
}

// failure traduit une erreur en résultat d'échec, sans détail interne.
func failure(err error) CheckResult {
	return CheckResult{Message: causeMessage(classifyError(err))}
}
