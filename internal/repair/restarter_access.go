package repair

import (
	"context"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/SimBienvenueHoulBoumi/devzone-sentinel/internal/watch"
)

// CanRestart demande à l'API si la sentinelle a elle-même le droit de redémarrer cette charge (Role par namespace).
func (r *KubeRestarter) CanRestart(ctx context.Context, key watch.AppKey) bool {
	resource := map[string]string{watch.KindDeployment: "deployments", watch.KindStatefulSet: "statefulsets"}[key.Kind]
	if resource == "" {
		return false
	}
	review, err := r.client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authorizationv1.ResourceAttributes{
			Verb: "patch", Group: "apps", Resource: resource, Namespace: key.Namespace, Name: key.Name,
		}},
	}, metav1.CreateOptions{})
	return err == nil && review.Status.Allowed
}
