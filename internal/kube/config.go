// Package kube loads the Kubernetes client configuration: the pod's own inside a cluster, the kubeconfig of the
// developer otherwise, so the API also runs on a workstation (#96).
package kube

import (
	"errors"
	"fmt"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Load returns the configuration and whether it comes from a kubeconfig (outside a cluster).
func Load() (*rest.Config, bool, error) {
	return load(rest.InClusterConfig, kubeconfig)
}

func load(inCluster, local func() (*rest.Config, error)) (*rest.Config, bool, error) {
	cfg, err := inCluster()
	if err == nil {
		return cfg, false, nil
	}
	// Inside a pod, a broken service account must stay an error: no silent fallback
	if !errors.Is(err, rest.ErrNotInCluster) {
		return nil, false, err
	}
	cfg, err = local()
	if err != nil {
		return nil, true, fmt.Errorf("not in a cluster, and no usable kubeconfig: %w", err)
	}
	return cfg, true, nil
}

// kubeconfig follows kubectl: KUBECONFIG, else ~/.kube/config, current context.
func kubeconfig() (*rest.Config, error) {
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{},
	).ClientConfig()
}

// DryRun gives the dry-run mode to apply. Outside a cluster, repairs only log unless DRY_RUN is set: a local run
// must not restart applications of the cluster by surprise.
func DryRun(configured, outOfCluster bool, lookup func(string) (string, bool)) bool {
	if _, set := lookup("DRY_RUN"); set || !outOfCluster {
		return configured
	}
	return true
}
