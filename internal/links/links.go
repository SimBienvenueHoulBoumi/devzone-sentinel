package links

import (
	"net/url"
	"regexp"
	"sort"
	"strings"

	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/labels"
	netlisters "k8s.io/client-go/listers/networking/v1"
)

// Annotations standard gethomepage.dev lues sur les Ingress et les IngressRoute.
const (
	annotationEnabled     = "gethomepage.dev/enabled"
	annotationName        = "gethomepage.dev/name"
	annotationDescription = "gethomepage.dev/description"
	annotationGroup       = "gethomepage.dev/group"
	annotationHref        = "gethomepage.dev/href"
	// annotationRoles : rôles qui ouvrent le service, séparés par des virgules (un seul suffit).
	annotationRoles = "devzone.dev/roles"
	// annotationMiddlewares : middlewares Traefik de la route ; sso-<rôle> donne le rôle exigé.
	annotationMiddlewares = "traefik.ingress.kubernetes.io/router.middlewares"
)

// Link is a portal entry discovered from an Ingress or an IngressRoute.
// Namespace n'est pas exposé en JSON : il ne sert qu'à l'usage interne, le contrat de /api/links reste inchangé.
type Link struct {
	Namespace   string `json:"-"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Group       string `json:"group"`
	URL         string `json:"url"`
	// Roles : rôles qui ouvrent le service ; vide, tout utilisateur connecté y a accès.
	Roles []string `json:"roles,omitempty"`
}

// AllowedFor indique si l'un des groupes ouvre le service. Aide à l'affichage : l'accès lui-même est contrôlé par
// Traefik et Zitadel.
func (l Link) AllowedFor(groups map[string]bool) bool {
	if len(l.Roles) == 0 {
		return true
	}
	for _, r := range l.Roles {
		if groups[r] {
			return true
		}
	}
	return false
}

// ssoMiddleware : référence d'un middleware sso-<rôle> du SSO de la plateforme (<namespace>-sso-<rôle>@kubernetescrd) ;
// le namespace peut lui-même s'appeler sso.
var ssoMiddleware = regexp.MustCompile(`^(?:.*-)?sso-([a-z0-9-]+)@kubernetescrd$`)

// rolesFrom : rôles annoncés par l'annotation, sinon celui du middleware SSO de la route.
func rolesFrom(ann map[string]string) []string {
	var out []string
	for _, r := range strings.Split(ann[annotationRoles], ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	if len(out) > 0 {
		return out
	}
	for _, mw := range strings.Split(ann[annotationMiddlewares], ",") {
		// sso-login ne demande que d'être connecté.
		if m := ssoMiddleware.FindStringSubmatch(strings.TrimSpace(mw)); m != nil && m[1] != "login" {
			out = append(out, m[1])
		}
	}
	return out
}

// LinkSource provides links to display on the portal.
type LinkSource interface {
	Links() []Link
}

// IngressLinkSource discovers links from watched Ingresses.
type IngressLinkSource struct {
	lister netlisters.IngressLister
}

// NewIngressLinkSource creates an IngressLinkSource.
func NewIngressLinkSource(lister netlisters.IngressLister) *IngressLinkSource {
	return &IngressLinkSource{lister: lister}
}

// Links retourne les liens des Ingress annotées gethomepage.dev/enabled: "true"
// et portant un gethomepage.dev/name non vide. L'URL vient de gethomepage.dev/href
// si c'est une URL https valide, sinon de "https://<host>/" (premier host de l'Ingress).
// Les Ingress sans URL valide sont ignorées. Tri par groupe puis par nom.
func (s *IngressLinkSource) Links() []Link {
	ings, err := s.lister.List(labels.Everything())
	if err != nil {
		return nil
	}
	out := make([]Link, 0, len(ings))
	for _, ing := range ings {
		if l, ok := linkFrom(ing.Namespace, ing.Annotations, ingressHost(ing)); ok {
			out = append(out, l)
		}
	}
	return sortLinks(out)
}

// ingressHost retourne le premier host de l'Ingress, ou "" si aucun.
func ingressHost(ing *netv1.Ingress) string {
	for _, rule := range ing.Spec.Rules {
		if rule.Host != "" {
			return rule.Host
		}
	}
	return ""
}

// linkFrom construit un lien à partir des annotations gethomepage.dev d'une ressource.
// Les règles sont communes aux Ingress et aux IngressRoute : enabled "true", name non vide,
// URL = href https valide, sinon "https://<host>/". Le booléen indique si la ressource est retenue.
func linkFrom(namespace string, ann map[string]string, host string) (Link, bool) {
	if ann[annotationEnabled] != "true" {
		return Link{}, false
	}
	name := ann[annotationName]
	if name == "" {
		return Link{}, false
	}
	u := hrefOrRoot(ann[annotationHref], host)
	if u == "" {
		return Link{}, false
	}
	return Link{
		Namespace:   namespace,
		Name:        name,
		Description: ann[annotationDescription],
		Group:       ann[annotationGroup],
		URL:         u,
		Roles:       rolesFrom(ann),
	}, true
}

// hrefOrRoot retourne href s'il est une URL https avec hôte, sinon la racine https de host, ou "" si aucun.
func hrefOrRoot(href, host string) string {
	if href != "" {
		if u, err := url.Parse(href); err == nil && u.Scheme == "https" && u.Host != "" {
			return href
		}
	}
	if host != "" {
		return "https://" + host + "/"
	}
	return ""
}

// sortLinks trie par groupe puis par nom.
func sortLinks(links []Link) []Link {
	sort.Slice(links, func(i, j int) bool {
		if links[i].Group != links[j].Group {
			return links[i].Group < links[j].Group
		}
		return links[i].Name < links[j].Name
	})
	return links
}

// MergedLinkSource fusionne plusieurs sources (Ingress, IngressRoute) en une seule liste.
type MergedLinkSource struct {
	sources []LinkSource
}

// NewMergedLinkSource crée une source qui concatène les liens de chaque source.
func NewMergedLinkSource(sources ...LinkSource) *MergedLinkSource {
	return &MergedLinkSource{sources: sources}
}

// Links retourne la fusion des sources, triée par groupe puis par nom, sans doublon d'URL.
// Pourquoi dédoublonner par URL : un même service peut être exposé par un Ingress et une IngressRoute ;
// on garde la première occurrence dans l'ordre de tri.
func (m *MergedLinkSource) Links() []Link {
	all := make([]Link, 0)
	for _, s := range m.sources {
		all = append(all, s.Links()...)
	}
	sorted := sortLinks(all)
	seen := make(map[string]bool, len(sorted))
	out := make([]Link, 0, len(sorted))
	for _, l := range sorted {
		if seen[l.URL] {
			continue
		}
		seen[l.URL] = true
		out = append(out, l)
	}
	return out
}
