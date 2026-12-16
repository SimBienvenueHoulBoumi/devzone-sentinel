package links

import (
	"sort"

	netv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/labels"
	netlisters "k8s.io/client-go/listers/networking/v1"
)

const (
	annotationName        = "devzone.sentinel/name"
	annotationDescription = "devzone.sentinel/description"
	annotationGroup       = "devzone.sentinel/group"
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

// Links returns links for ingresses annotated with devzone.sentinel/name.
func (s *IngressLinkSource) Links() []Link {
	ings, err := s.lister.List(labels.Everything())
	if err != nil {
		return nil
	}
	out := make([]Link, 0, len(ings))
	for _, ing := range ings {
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

func ingressURL(ing *netv1.Ingress) string {
	for _, rule := range ing.Spec.Rules {
		if rule.Host == "" {
			continue
		}
		path := "/"
		if rule.HTTP != nil && len(rule.HTTP.Paths) > 0 {
			p := rule.HTTP.Paths[0].Path
			if p != "" {
				path = p
			}
		}
		return "https://" + rule.Host + path
	}
	return ""
}
