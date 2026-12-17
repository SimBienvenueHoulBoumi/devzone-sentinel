package links

import (
	"context"
	"regexp"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/tools/cache"
)

// IngressRouteGVR désigne les IngressRoute Traefik (CRD traefik.io/v1alpha1).
var IngressRouteGVR = schema.GroupVersionResource{Group: "traefik.io", Version: "v1alpha1", Resource: "ingressroutes"}

// hostRe capte le premier hôte de Host(`...`) dans une règle Traefik.
// Pourquoi \b : évite de confondre Host(`...`) avec un identifiant qui se termine par Host.
var hostRe = regexp.MustCompile("\\bHost\\(`([^`]+)`")

// hostFromMatch extrait le premier hôte d'une règle Traefik ("" si absent).
// Exemples : Host(`a`) → a ; Host(`a`) && PathPrefix(`/x`) → a ; Host(`a`, `b`) → a.
func hostFromMatch(match string) string {
	m := hostRe.FindStringSubmatch(match)
	if m == nil {
		return ""
	}
	return m[1]
}

// IngressRouteLinkSource découvre les liens à partir des IngressRoute.
type IngressRouteLinkSource struct {
	lister cache.GenericLister
}

// NewIngressRouteLinkSource crée la source ; un lister nil donne une liste vide.
func NewIngressRouteLinkSource(lister cache.GenericLister) *IngressRouteLinkSource {
	return &IngressRouteLinkSource{lister: lister}
}

// Links retourne les liens des IngressRoute, avec les mêmes règles que les Ingress.
// L'hôte vient de la première route (spec.routes[0].match).
func (s *IngressRouteLinkSource) Links() []Link {
	out := make([]Link, 0)
	if s.lister == nil {
		return out
	}
	objs, err := s.lister.List(labels.Everything())
	if err != nil {
		return out
	}
	for _, o := range objs {
		u, ok := o.(*unstructured.Unstructured)
		if !ok {
			continue
		}
		if l, ok := ingressRouteLink(u); ok {
			out = append(out, l)
		}
	}
	return sortLinks(out)
}

// ingressRouteLink construit le lien d'une IngressRoute ; le booléen indique si elle est retenue.
func ingressRouteLink(u *unstructured.Unstructured) (Link, bool) {
	host := ""
	routes, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "routes")
	if list, ok := routes.([]any); ok && len(list) > 0 {
		if first, ok := list[0].(map[string]any); ok {
			match, _ := first["match"].(string)
			host = hostFromMatch(match)
		}
	}
	return linkFrom(u.GetNamespace(), u.GetAnnotations(), host)
}

// IngressRouteAvailable indique si l'API sert le CRD IngressRoute.
// Un groupe absent (404) donne false sans erreur ; toute autre erreur de discovery est renvoyée.
func IngressRouteAvailable(disco discovery.DiscoveryInterface) (bool, error) {
	list, err := disco.ServerResourcesForGroupVersion(IngressRouteGVR.GroupVersion().String())
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, r := range list.APIResources {
		if r.Name == IngressRouteGVR.Resource {
			return true, nil
		}
	}
	return false, nil
}

// StartIngressRouteLister démarre l'informer dynamique des IngressRoute et renvoie son lister.
// Non bloquant : tant que le cache n'est pas synchronisé, la source renvoie une liste partielle.
// À n'appeler que si le CRD existe (voir IngressRouteAvailable), sinon l'informer boucle sur des erreurs.
func StartIngressRouteLister(ctx context.Context, client dynamic.Interface) cache.GenericLister {
	factory := dynamicinformer.NewDynamicSharedInformerFactory(client, 0)
	lister := factory.ForResource(IngressRouteGVR).Lister()
	factory.Start(ctx.Done())
	return lister
}
