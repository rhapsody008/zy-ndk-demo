package info

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rhapsody008/zy-ndk-demo/internal/kube"
)

// fakeAPI serves canned Kubernetes API responses.
func fakeAPI(t *testing.T, routes map[string]string) *kube.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &kube.Client{BaseURL: srv.URL, TokenFile: tokenFile, HTTP: srv.Client()}
}

func routes(mountPath string) map[string]string {
	return map[string]string{
		"/api/v1/namespaces/kube-system": `{"metadata":{"name":"kube-system","uid":"cluster-uid-1"}}`,
		"/api/v1/nodes/node-a": `{"metadata":{"name":"node-a","annotations":{
			"cluster.x-k8s.io/cluster-name":"demo-a"}}}`,
		"/api/v1/namespaces/ndk-demo/pods/journal-xyz": `{
			"spec": {
				"volumes": [
					{"name": "tmp"},
					{"name": "data", "persistentVolumeClaim": {"claimName": "journal-data"}}
				],
				"containers": [{"volumeMounts": [
					{"name": "tmp", "mountPath": "/tmp"},
					{"name": "data", "mountPath": "` + mountPath + `"}
				]}]
			},
			"status": {"podIP": "10.0.0.7"}
		}`,
		"/api/v1/namespaces/ndk-demo/persistentvolumeclaims/journal-data": `{
			"metadata": {"name": "journal-data", "uid": "uid-pvc-1",
				"creationTimestamp": "2026-02-01T10:00:00Z"},
			"spec": {"storageClassName": "nutanix-volume", "volumeName": "pvc-abc",
				"dataSource": {"kind": "VolumeSnapshot", "name": "ndk-snap-1"}},
			"status": {"capacity": {"storage": "1Gi"}}
		}`,
		"/api/v1/persistentvolumes/pvc-abc": `{
			"metadata": {"name": "pvc-abc", "uid": "uid-pv-1"},
			"spec": {"csi": {"volumeHandle": "00000000-1111-2222-3333-444444444444"}}
		}`,
	}
}

func testGatherer(t *testing.T) *Gatherer {
	t.Helper()
	dir := t.TempDir()
	return &Gatherer{
		Kube:         fakeAPI(t, routes(dir)),
		DataDir:      dir,
		PodName:      "journal-xyz",
		PodNamespace: "ndk-demo",
		NodeName:     "node-a",
		ClusterName:  "env-cluster",
	}
}

func TestGather(t *testing.T) {
	g := testGatherer(t)
	in := g.Gather(context.Background())

	if len(in.Errors) != 0 {
		t.Fatalf("unexpected lookup errors: %v", in.Errors)
	}
	if !in.InCluster {
		t.Error("InCluster = false, want true")
	}
	if in.ClusterName != "demo-a" {
		t.Errorf("cluster name = %q, want the node annotation demo-a", in.ClusterName)
	}
	if in.ClusterID != "cluster-uid-1" {
		t.Errorf("cluster ID = %q", in.ClusterID)
	}
	if in.PodIP != "10.0.0.7" || in.PodName != "journal-xyz" || in.PodNamespace != "ndk-demo" {
		t.Errorf("pod = %q/%q/%q", in.PodNamespace, in.PodName, in.PodIP)
	}

	if in.PVC != "journal-data" || in.PVCUID != "uid-pvc-1" {
		t.Errorf("pvc = %q uid %q", in.PVC, in.PVCUID)
	}
	if in.StorageClass != "nutanix-volume" || in.Capacity != "1Gi" {
		t.Errorf("storage class %q, capacity %q", in.StorageClass, in.Capacity)
	}
	if in.PVCCreated != "2026-02-01T10:00:00Z" {
		t.Errorf("pvc created = %q", in.PVCCreated)
	}
	if in.RestoredFrom != "VolumeSnapshot/ndk-snap-1" {
		t.Errorf("restored from = %q", in.RestoredFrom)
	}
	if in.PV != "pvc-abc" || in.PVUID != "uid-pv-1" || in.PVHandle != "00000000-1111-2222-3333-444444444444" {
		t.Errorf("pv = %q uid %q handle %q", in.PV, in.PVUID, in.PVHandle)
	}

	if in.DataPath != g.DataDir || in.TotalBytes == 0 {
		t.Errorf("disk = %q total %d", in.DataPath, in.TotalBytes)
	}
	if in.SameCluster || in.Identity.VolumeID != "" {
		t.Errorf("identity should be absent before EnsureIdentity: %+v", in.Identity)
	}

	// A birth certificate written on this cluster makes SameCluster true.
	birth, err := EnsureIdentity(g.DataDir, Identity{CreatedOnCluster: "demo-a", CreatedOnClusterID: "cluster-uid-1"})
	if err != nil {
		t.Fatalf("EnsureIdentity: %v", err)
	}
	again := g.Gather(context.Background())
	if !again.SameCluster || again.Identity.VolumeID != birth.VolumeID {
		t.Errorf("after birth: SameCluster = %v, identity = %+v", again.SameCluster, again.Identity)
	}
}

func TestGatherRestoredFromRef(t *testing.T) {
	g := testGatherer(t)
	r := routes(g.DataDir)
	r["/api/v1/namespaces/ndk-demo/persistentvolumeclaims/journal-data"] = `{
		"metadata": {"name": "journal-data", "uid": "uid-pvc-2"},
		"spec": {"volumeName": "pvc-abc",
			"dataSourceRef": {"kind": "VolumeSnapshot", "name": "ndk-snap-2"}},
		"status": {"capacity": {"storage": "2Gi"}}
	}`
	g.Kube = fakeAPI(t, r)
	if in := g.Gather(context.Background()); in.RestoredFrom != "VolumeSnapshot/ndk-snap-2" {
		t.Errorf("restored from = %q, want the dataSourceRef", in.RestoredFrom)
	}
}

func TestGatherWithoutNodeFallsBackToEnv(t *testing.T) {
	g := testGatherer(t)
	r := routes(g.DataDir)
	delete(r, "/api/v1/nodes/node-a")
	g.Kube = fakeAPI(t, r)

	in := g.Gather(context.Background())
	if in.ClusterName != "env-cluster" {
		t.Errorf("cluster name = %q, want the CLUSTER_NAME fallback", in.ClusterName)
	}
	if len(in.Errors) == 0 {
		t.Fatal("expected the failed node lookup to be reported, got no errors")
	}
	if !strings.Contains(in.Errors[0], "node node-a") {
		t.Errorf("error %q does not mention the node lookup", in.Errors[0])
	}
	// A missing node must not stop the rest of the story.
	if in.PVC != "journal-data" {
		t.Errorf("volume lookup was skipped: pvc %q", in.PVC)
	}
}

func TestGatherOutsideCluster(t *testing.T) {
	g := &Gatherer{DataDir: t.TempDir()}
	in := g.Gather(context.Background())
	if in.InCluster {
		t.Error("InCluster = true without a kube client")
	}
	if in.ClusterName != "unknown" {
		t.Errorf("cluster name = %q, want unknown", in.ClusterName)
	}
	if in.PodName == "" {
		t.Error("pod name is empty, want the hostname fallback")
	}
	if in.DiskError != "" && in.TotalBytes == 0 {
		t.Errorf("data directory unusable: %s", in.DiskError)
	}
}

func TestEnsureIdentityCreatesOnce(t *testing.T) {
	dir := t.TempDir()
	first, err := EnsureIdentity(dir, Identity{CreatedOnCluster: "demo-a", CreatedOnClusterID: "id-a", CreatedByPod: "pod-1"})
	if err != nil {
		t.Fatalf("EnsureIdentity: %v", err)
	}
	if len(first.VolumeID) != 8 || first.CreatedAt.IsZero() {
		t.Fatalf("birth certificate = %+v", first)
	}
	second, err := EnsureIdentity(dir, Identity{CreatedOnCluster: "demo-b", CreatedOnClusterID: "id-b"})
	if err != nil {
		t.Fatalf("EnsureIdentity again: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("second call rewrote the record: %+v, want %+v", second, first)
	}
	if b, err := os.ReadFile(filepath.Join(dir, identityFile)); err != nil || !strings.Contains(string(b), "demo-a") {
		t.Errorf("record on disk = %q, err %v", b, err)
	}
}
