package audit

import (
	"fmt"
	"strings"
	"time"
)

// Identifiers of the four audit checks. They are a contract for the console.
const (
	CheckImageWithoutTag       = "image-without-tag"
	CheckContainerRoot         = "container-root"
	CheckMissingResourceLimits = "missing-resource-limits"
	CheckIngressWithoutTLS     = "ingress-without-tls"
)

// Report is the latest audit report computed by the platform for a cluster.
type Report struct {
	ClusterID   string    `json:"clusterId"`
	GeneratedAt time.Time `json:"generatedAt"`
	Checks      []Check   `json:"checks"`
}

// Check is the result of one check: OK is true when there are no findings.
type Check struct {
	ID       string    `json:"id"`
	OK       bool      `json:"ok"`
	Findings []Finding `json:"findings"`
}

// Finding describes an item to fix. Messages are produced by the platform, never by the agent.
type Finding struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Container string `json:"container,omitempty"`
	Message   string `json:"message"`
}

// Evaluate computes the four checks from an already validated inventory.
// Why on the platform side: data from the agent is untrusted and must not dictate the verdict.
func Evaluate(clusterID string, inv Inventory, now time.Time) Report {
	imageFindings := []Finding{}
	rootFindings := []Finding{}
	limitFindings := []Finding{}
	ingressFindings := []Finding{}

	for _, pod := range inv.Pods {
		for _, c := range pod.Containers {
			base := Finding{Namespace: pod.Namespace, Kind: "Pod", Name: pod.Name, Container: c.Name}
			if imageWithoutTag(c.Image) {
				f := base
				f.Message = fmt.Sprintf("image %q has no tag", c.Image)
				imageFindings = append(imageFindings, f)
			}
			if runsAsRoot(pod.SecurityContext, c.SecurityContext) {
				f := base
				f.Message = "container may run as root"
				rootFindings = append(rootFindings, f)
			}
			if c.Resources.Limits.CPU == "" || c.Resources.Limits.Memory == "" {
				f := base
				f.Message = "resource limits missing (cpu and/or memory)"
				limitFindings = append(limitFindings, f)
			}
		}
	}
	for _, ing := range inv.Ingresses {
		if len(ing.TLSHosts) == 0 {
			ingressFindings = append(ingressFindings, Finding{
				Namespace: ing.Namespace,
				Kind:      "Ingress",
				Name:      ing.Name,
				Message:   "Ingress without TLS",
			})
		}
	}

	return Report{
		ClusterID:   clusterID,
		GeneratedAt: now.UTC(),
		Checks: []Check{
			newCheck(CheckImageWithoutTag, imageFindings),
			newCheck(CheckContainerRoot, rootFindings),
			newCheck(CheckMissingResourceLimits, limitFindings),
			newCheck(CheckIngressWithoutTLS, ingressFindings),
		},
	}
}

func newCheck(id string, findings []Finding) Check {
	return Check{ID: id, OK: len(findings) == 0, Findings: findings}
}

// imageWithoutTag recognizes an image with no tag: a digest (@sha256:...) is pinned, so accepted.
// A registry port (localhost:5000/repo) is not a tag: only the last segment is inspected.
func imageWithoutTag(image string) bool {
	if image == "" || strings.Contains(image, "@") {
		return image == ""
	}
	lastSlash := strings.LastIndex(image, "/")
	lastColon := strings.LastIndex(image, ":")
	return lastColon <= lastSlash
}

// runsAsRoot resolves the container's effective context (otherwise the Pod's).
// A container counts as non-root if it requests runAsNonRoot=true or a strictly positive uid;
// an explicit uid 0 remains root even if runAsNonRoot is misconfigured. With no setting, Kubernetes runs as root.
func runsAsRoot(podSC, containerSC SecurityContext) bool {
	nonRoot := containerSC.RunAsNonRoot
	if nonRoot == nil {
		nonRoot = podSC.RunAsNonRoot
	}
	user := containerSC.RunAsUser
	if user == nil {
		user = podSC.RunAsUser
	}
	if user != nil && *user == 0 {
		return true
	}
	if nonRoot != nil && *nonRoot {
		return false
	}
	if user != nil && *user > 0 {
		return false
	}
	return true
}
