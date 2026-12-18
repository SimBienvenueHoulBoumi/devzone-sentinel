package watch

import (
	"sync"
	"testing"
	"time"
)

func TestStoreSnapshotOrder(t *testing.T) {
	s := NewStore()
	now := time.Now()
	s.Update(AppState{Key: AppKey{Kind: KindDeployment, Namespace: "b", Name: "x"}, Healthy: true, Since: now})
	s.Update(AppState{Key: AppKey{Kind: KindDeployment, Namespace: "a", Name: "z"}, Healthy: true, Since: now})
	s.Update(AppState{Key: AppKey{Kind: KindDeployment, Namespace: "a", Name: "a"}, Healthy: true, Since: now})

	got := s.Snapshot()
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}
	if got[0].Key.Namespace != "a" || got[0].Key.Name != "a" {
		t.Fatalf("got[0] = %+v", got[0].Key)
	}
	if got[1].Key.Namespace != "a" || got[1].Key.Name != "z" {
		t.Fatalf("got[1] = %+v", got[1].Key)
	}
	if got[2].Key.Namespace != "b" || got[2].Key.Name != "x" {
		t.Fatalf("got[2] = %+v", got[2].Key)
	}
}

func TestStoreGetAndUpdate(t *testing.T) {
	s := NewStore()
	key := AppKey{Kind: KindDeployment, Namespace: "ns", Name: "app"}
	if _, ok := s.Get(key); ok {
		t.Fatalf("expected missing key")
	}
	changed := s.Update(AppState{Key: key, Healthy: true, Since: time.Unix(0, 0)})
	if !changed {
		t.Fatalf("expected changed on first update")
	}
	changed = s.Update(AppState{Key: key, Healthy: true, Since: time.Unix(0, 0)})
	if changed {
		t.Fatalf("expected no change on same state")
	}
	got, ok := s.Get(key)
	if !ok || !got.Healthy {
		t.Fatalf("unexpected get: %+v ok=%v", got, ok)
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	s := NewStore()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			s.Update(AppState{Key: AppKey{Kind: KindDeployment, Namespace: "ns", Name: "app"}, Healthy: i%2 == 0, Since: time.Unix(int64(i), 0)})
		}(i)
		go func() {
			defer wg.Done()
			_ = s.Snapshot()
			_, _ = s.Get(AppKey{Kind: KindDeployment, Namespace: "ns", Name: "app"})
		}()
	}
	wg.Wait()
}

func TestStoreDelete(t *testing.T) {
	s := NewStore()
	key := AppKey{Kind: KindDeployment, Namespace: "shop", Name: "api"}
	s.Update(AppState{Key: key, Reason: ReasonCrashLoopBackOff})

	prev, ok := s.Delete(key)
	if !ok || prev.Reason != ReasonCrashLoopBackOff {
		t.Fatalf("Delete = %+v, %v ; veut l'état précédent", prev, ok)
	}
	if _, ok := s.Get(key); ok {
		t.Fatal("clé encore présente après Delete")
	}
	if _, ok := s.Delete(key); ok {
		t.Fatal("second Delete : veut false")
	}
}
