package settings

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const (
	// tokenMinLen et tokenMaxLen bornent la longueur d'un jeton GitLab.
	tokenMinLen = 20
	tokenMaxLen = 255
	// maxPathLen borne un chemin de projet GitLab.
	maxPathLen = 255
)

var (
	// gitlabProjectRe accepte « groupe/projet » et les sous-groupes (« groupe/sous/projet »).
	gitlabProjectRe = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+$`)
	// branchRe est la forme de base d'un nom de branche Git ; les règles de détail sont dans validBranch.
	branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	// harborProjectRe est un nom de projet Harbor : minuscules, chiffres et séparateurs isolés.
	harborProjectRe = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)
)

// FieldError décrit un champ refusé. Le message est court et lisible ; il ne contient jamais la valeur saisie.
type FieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// maxActivityRetentionDays borne le délai de conservation à dix ans : au-delà, « ne jamais supprimer » (0) convient.
const maxActivityRetentionDays = 3650

// ValidateValues contrôle les valeurs des clés du contrat présentes dans values.
// Pourquoi seulement les clés présentes : une mise à jour est partielle, les autres réglages ne sont pas revalidés.
// Une valeur vide est refusée : elle ne peut pas remplacer un réglage existant.
func ValidateValues(values map[string]string) []FieldError {
	var errs []FieldError
	for _, key := range Keys {
		value, ok := values[key]
		if !ok {
			continue
		}
		if msg := validateField(key, value); msg != "" {
			errs = append(errs, FieldError{Field: key, Message: msg})
		}
	}
	return errs
}

// validateField renvoie le message d'erreur d'une valeur, ou « » si elle est valide.
func validateField(key, value string) string {
	if value == "" {
		if key == KeyRegistryURL {
			return "" // Registre facultatif : sans lui, rien n'est contrôlé et aucun déploiement n'est accepté.
		}
		return "value required"
	}
	switch key {
	case KeyGitOpsURL, KeyRegistryURL:
		if !validHTTPSBase(value) {
			return "https URL expected, without path or query (e.g. https://gitlab.example.internal)"
		}
	case KeyGitOpsProject:
		if len(value) > maxPathLen || !gitlabProjectRe.MatchString(value) {
			return "project path expected as group/project"
		}
	case KeyGitOpsBranch:
		if !validBranch(value) {
			return "invalid Git branch name"
		}
	case KeyRegistryProj:
		if !harborProjectRe.MatchString(value) {
			return "Harbor project expected (lowercase letters, digits and separators)"
		}
	case KeyRepairMode:
		if value != ModeOff && value != ModeDryRun && value != ModeActive {
			return "mode expected: off, dry-run or active"
		}
	case KeyActivityRetention:
		if n, err := strconv.Atoi(value); err != nil || n < 0 || n > maxActivityRetentionDays {
			return "number of days expected, from 0 (never) to 3650"
		}
	}
	return ""
}

// validHTTPSBase accepte une URL https de base : hôte obligatoire, sans identifiants, chemin ni requête.
// Pourquoi refuser le chemin : le préfixe d'image et les appels à l'API en dépendent.
func validHTTPSBase(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Host != "" && u.User == nil &&
		(u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == ""
}

// validBranch applique la forme de base puis les règles de git check-ref-format utiles ici.
func validBranch(name string) bool {
	if !branchRe.MatchString(name) {
		return false
	}
	return !strings.Contains(name, "..") && !strings.Contains(name, "//") &&
		!strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, ".lock")
}

// ValidateToken contrôle la forme d'un jeton GitLab : longueur bornée, sans espace ni retour à la ligne.
// Pourquoi ne pas renvoyer la valeur : elle ne doit jamais apparaître dans une réponse ni un journal.
func ValidateToken(value string) []FieldError {
	if len(value) < tokenMinLen || len(value) > tokenMaxLen || strings.ContainsAny(value, " \t\r\n") {
		return []FieldError{{Field: "value", Message: "GitLab token expected: 20 to 255 characters, no space"}}
	}
	return nil
}
