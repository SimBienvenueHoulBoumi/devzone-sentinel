package links

import (
	"net/url"
	"sort"

	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/labels"
	netlisters "k8s.io/client-go/listers/networking/v1"
)

// Annotations standard gethomepage.dev lues sur les Ingress.
const (
	annotationEnabled     = "gethomepage.dev/enabled"
	annotationName        = "gethomepage.dev/name"
	annotationDescription = "gethomepage.dev/description"
	annotationGroup       = "gethomepage.dev/group"
	annotationHref        = "gethomepage.dev/href"
)

// Link is a portal entry discovered from an Ingress.
type Link struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Group       string `json:"group"`
	URL         string `json:"url"`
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
		if ing.Annotations[annotationEnabled] != "true" {
			continue
		}
		name := ing.Annotations[annotationName]
		if name == "" {
			continue
		}
		url := ingressURL(ing)
		if url == "" {
			continue
		}
		out = append(out, Link{
			Name:        name,
			Description: ing.Annotations[annotationDescription],
			Group:       ing.Annotations[annotationGroup],
			URL:         url,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ingressURL retourne l'href annoté s'il est une URL https avec hôte,
// sinon la racine https du premier host de l'Ingress, ou "" si aucun.
func ingressURL(ing *netv1.Ingress) string {
	if href := ing.Annotations[annotationHref]; href != "" {
		if u, err := url.Parse(href); err == nil && u.Scheme == "https" && u.Host != "" {
			return href
		}
	}
	for _, rule := range ing.Spec.Rules {
		if rule.Host != "" {
			return "https://" + rule.Host + "/"
		}
	}
	return ""
}
