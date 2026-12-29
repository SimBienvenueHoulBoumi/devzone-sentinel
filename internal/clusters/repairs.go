package clusters

import (
	"context"
	"time"
)

// Bornes des réparations rapportées, plus larges que celles de l'agent (20 résultats, raison de 200 caractères).
const (
	maxRepairs      = 64
	maxRepairKinds  = 16
	maxRepairReason = 1024
)

// RepairResult est l'issue d'une réparation demandée à l'agent (devzone-agent #233).
type RepairResult struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	Target     string     `json:"target"`
	State      string     `json:"state"`
	Reason     string     `json:"reason"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt"`
}

func validRepairs(kinds []string, results []RepairResult) bool {
	if len(kinds) > maxRepairKinds || len(results) > maxRepairs {
		return false
	}
	for _, k := range kinds {
		if k == "" || len(k) > maxFieldLen {
			return false
		}
	}
	for _, r := range results {
		if r.ID == "" || len(r.ID) > maxFieldLen || len(r.Kind) > maxFieldLen || len(r.Target) > 3*maxFieldLen ||
			len(r.State) > maxFieldLen || len(r.Reason) > maxRepairReason {
			return false
		}
	}
	return true
}

// Find renvoie le cluster de ce nom et ce que son agent a rapporté ; ok est faux s'il n'est pas enregistré.
func (r *Registry) Find(ctx context.Context, name string) (view View, info AgentInfo, ok bool, err error) {
	views, err := r.List(ctx)
	if err != nil {
		return View{}, AgentInfo{}, false, err
	}
	// Plusieurs enregistrements du même nom (agent réinstallé) : le cluster connecté compte.
	for _, v := range views {
		if v.Name == name && (!ok || v.Status == StatusConnected) {
			view, ok = v, true
		}
	}
	if !ok {
		return View{}, AgentInfo{}, false, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.presence[view.ID]; p != nil {
		info = p.info
	}
	return view, info, true, nil
}
