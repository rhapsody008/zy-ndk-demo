// Package info gathers the cluster, pod, volume and data-directory facts shown
// in the UI, and keeps the volume "birth certificate" written on first start.
package info

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rhapsody008/zy-ndk-demo/internal/kube"
)

// Info is the whole /api/info payload, grouped per UI tile.
type Info struct {
	InCluster bool `json:"in_cluster"`

	ClusterName string `json:"cluster_name"`
	ClusterID   string `json:"cluster_id"`

	PodName      string `json:"pod_name"`
	PodNamespace string `json:"pod_namespace"`
	PodNode      string `json:"pod_node"`
	PodIP        string `json:"pod_ip"`

	PVC          string `json:"pvc"`
	PVCUID       string `json:"pvc_uid"`
	StorageClass string `json:"storage_class"`
	Capacity     string `json:"capacity"`
	PVCCreated   string `json:"pvc_created"`
	RestoredFrom string `json:"restored_from,omitempty"`
	PV           string `json:"pv"`
	PVUID        string `json:"pv_uid"`
	PVHandle     string `json:"pv_handle"`

	DataPath   string `json:"data_path"`
	TotalBytes uint64 `json:"total_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	Photos     int    `json:"photos"`
	PhotoBytes int64  `json:"photo_bytes"`
	DiskError  string `json:"disk_error,omitempty"`

	Identity    Identity `json:"identity"`
	SameCluster bool     `json:"same_cluster"`
	Errors      []string `json:"errors"`
}

// Identity is the "birth certificate" of the volume: written once, never
// overwritten, so a volume moved to another cluster can say where it was born.
type Identity struct {
	VolumeID           string    `json:"volume_id"`
	CreatedAt          time.Time `json:"created_at"`
	CreatedOnCluster   string    `json:"created_on_cluster"`
	CreatedOnClusterID string    `json:"created_on_cluster_id"`
	CreatedByPod       string    `json:"created_by_pod"`
	CreatedOnPVCUID    string    `json:"created_on_pvc_uid"`
}

// Gatherer collects the facts above. Kube is nil when the app runs locally.
type Gatherer struct {
	Kube         *kube.Client
	DataDir      string
	PodName      string
	PodNamespace string
	PodIP        string
	NodeName     string
	ClusterName  string // CLUSTER_NAME fallback when the node has no CAPI annotation
	PVCName      string // PVC_NAME override when the mount cannot be detected
}

// Gather reads every fact it can. A failing lookup is recorded in Errors and
// leaves that field empty; nothing here is fatal.
func (g *Gatherer) Gather(ctx context.Context) Info {
	out := Info{
		InCluster:    g.Kube != nil,
		ClusterName:  g.ClusterName,
		PodName:      g.PodName,
		PodNamespace: g.PodNamespace,
		PodNode:      g.NodeName,
		PodIP:        g.PodIP,
		DataPath:     g.DataDir,
		Errors:       []string{},
	}
	if out.PodName == "" {
		out.PodName, _ = os.Hostname()
	}
	if out.ClusterName == "" {
		out.ClusterName = "unknown"
	}
	if g.Kube != nil {
		g.cluster(ctx, &out)
		g.volume(ctx, &out)
	} else if g.ClusterName != "" {
		// Local run: no kube-system UID, so let CLUSTER_NAME stand in for the
		// cluster ID to rehearse the "volume moved" callout.
		out.ClusterID = "local:" + g.ClusterName
	}
	g.disk(&out)
	if id, err := readIdentity(filepath.Join(g.DataDir, identityFile)); err == nil {
		out.Identity = id
		out.SameCluster = id.CreatedOnClusterID != "" && id.CreatedOnClusterID == out.ClusterID
	} else if !errors.Is(err, os.ErrNotExist) {
		g.fail(&out, "volume identity: %v", err)
	}
	return out
}

func (g *Gatherer) fail(out *Info, format string, args ...any) {
	out.Errors = append(out.Errors, fmt.Sprintf(format, args...))
}

func (g *Gatherer) cluster(ctx context.Context, out *Info) {
	var ns struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if err := g.Kube.Get(ctx, "/api/v1/namespaces/kube-system", &ns); err != nil {
		g.fail(out, "namespace kube-system: %v", err)
	} else {
		out.ClusterID = ns.Metadata.UID
	}

	if out.PodNode == "" {
		return
	}
	var node struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := g.Kube.Get(ctx, "/api/v1/nodes/"+url.PathEscape(out.PodNode), &node); err != nil {
		g.fail(out, "node %s: %v", out.PodNode, err)
		return
	}
	if name := node.Metadata.Annotations["cluster.x-k8s.io/cluster-name"]; name != "" {
		out.ClusterName = name
	}
}

func (g *Gatherer) volume(ctx context.Context, out *Info) {
	pvc := g.PVCName
	if g.PodName != "" && pvc == "" {
		var pod podResource
		path := "/api/v1/namespaces/" + url.PathEscape(g.namespace()) + "/pods/" + url.PathEscape(g.PodName)
		if err := g.Kube.Get(ctx, path, &pod); err != nil {
			g.fail(out, "pod %s: %v", g.PodName, err)
		} else {
			pvc = pvcFor(pod, g.DataDir)
			if out.PodIP == "" {
				out.PodIP = pod.Status.PodIP
			}
		}
	}
	if pvc == "" {
		return
	}

	var claim struct {
		Metadata struct {
			Name              string `json:"name"`
			UID               string `json:"uid"`
			CreationTimestamp string `json:"creationTimestamp"`
		} `json:"metadata"`
		Spec struct {
			StorageClassName string     `json:"storageClassName"`
			VolumeName       string     `json:"volumeName"`
			DataSource       dataSource `json:"dataSource"`
			DataSourceRef    dataSource `json:"dataSourceRef"`
		} `json:"spec"`
		Status struct {
			Capacity map[string]string `json:"capacity"`
		} `json:"status"`
	}
	path := "/api/v1/namespaces/" + url.PathEscape(g.namespace()) + "/persistentvolumeclaims/" + url.PathEscape(pvc)
	if err := g.Kube.Get(ctx, path, &claim); err != nil {
		g.fail(out, "pvc %s: %v", pvc, err)
		return
	}
	out.PVC, out.PVCUID = claim.Metadata.Name, claim.Metadata.UID
	out.PVCCreated = claim.Metadata.CreationTimestamp
	out.Capacity = claim.Status.Capacity["storage"]
	out.StorageClass = claim.Spec.StorageClassName
	out.RestoredFrom = restoredFrom(claim.Spec.DataSource, claim.Spec.DataSourceRef)

	if claim.Spec.VolumeName == "" {
		return
	}
	var pv struct {
		Metadata struct {
			Name string `json:"name"`
			UID  string `json:"uid"`
		} `json:"metadata"`
		Spec struct {
			CSI struct {
				VolumeHandle string `json:"volumeHandle"`
			} `json:"csi"`
		} `json:"spec"`
	}
	if err := g.Kube.Get(ctx, "/api/v1/persistentvolumes/"+url.PathEscape(claim.Spec.VolumeName), &pv); err != nil {
		g.fail(out, "pv %s: %v", claim.Spec.VolumeName, err)
		return
	}
	out.PV, out.PVUID, out.PVHandle = pv.Metadata.Name, pv.Metadata.UID, pv.Spec.CSI.VolumeHandle
}

func (g *Gatherer) namespace() string {
	if g.PodNamespace != "" {
		return g.PodNamespace
	}
	return "default"
}

func (g *Gatherer) disk(out *Info) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(g.DataDir, &st); err != nil {
		out.DiskError = err.Error()
		return
	}
	bs := uint64(st.Bsize)
	out.TotalBytes, out.FreeBytes = st.Blocks*bs, st.Bavail*bs
	out.UsedBytes = out.TotalBytes - out.FreeBytes
}

// pvcFor returns the PVC mounted at (or above) dir.
func pvcFor(pod podResource, dir string) string {
	claims := map[string]string{}
	for _, vol := range pod.Spec.Volumes {
		if vol.PersistentVolumeClaim != nil {
			claims[vol.Name] = vol.PersistentVolumeClaim.ClaimName
		}
	}
	claim, best := "", ""
	for _, c := range pod.Spec.Containers {
		for _, m := range c.VolumeMounts {
			if claims[m.Name] == "" || (dir != m.MountPath && !strings.HasPrefix(dir, m.MountPath+"/")) {
				continue
			}
			if len(m.MountPath) >= len(best) { // the longest match is the real mount
				claim, best = claims[m.Name], m.MountPath
			}
		}
	}
	return claim
}

type dataSource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// restoredFrom renders "kind/name" for the PVC's data source, if any.
func restoredFrom(ds, ref dataSource) string {
	if ds.Name != "" {
		return ds.Kind + "/" + ds.Name
	}
	if ref.Name != "" {
		return ref.Kind + "/" + ref.Name
	}
	return ""
}

// podResource is the slice of a pod this app reads: which PVC is mounted where.
type podResource struct {
	Spec struct {
		Volumes []struct {
			Name                  string `json:"name"`
			PersistentVolumeClaim *struct {
				ClaimName string `json:"claimName"`
			} `json:"persistentVolumeClaim"`
		} `json:"volumes"`
		Containers []struct {
			VolumeMounts []struct {
				Name      string `json:"name"`
				MountPath string `json:"mountPath"`
			} `json:"volumeMounts"`
		} `json:"containers"`
	} `json:"spec"`
	Status struct {
		PodIP string `json:"podIP"`
	} `json:"status"`
}

const identityFile = ".volume-id.json"

// EnsureIdentity returns the birth record stored in dir, creating it exactly
// once. An existing record is never overwritten: that is what makes the
// failover story visible.
func EnsureIdentity(dir string, seed Identity) (Identity, error) {
	path := filepath.Join(dir, identityFile)
	id, err := readIdentity(path)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return Identity{}, err
	}

	var r [4]byte
	if _, err := rand.Read(r[:]); err != nil {
		return Identity{}, fmt.Errorf("random volume id: %w", err)
	}
	seed.VolumeID = hex.EncodeToString(r[:])
	seed.CreatedAt = time.Now().UTC()
	body, err := json.MarshalIndent(seed, "", "  ")
	if err != nil {
		return Identity{}, err
	}
	body = append(body, '\n')

	// Write a synced temp file, then hard-link it into place: link fails if the
	// certificate already exists, so it is never overwritten and never partial.
	f, err := os.CreateTemp(dir, ".volume-id-*.tmp")
	if err != nil {
		return Identity{}, fmt.Errorf("create volume identity: %w", err)
	}
	defer os.Remove(f.Name())
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return Identity{}, fmt.Errorf("write volume identity: %w", err)
	}
	if err := os.Link(f.Name(), path); errors.Is(err, os.ErrExist) { // another pod won the race
		return readIdentity(path)
	} else if err != nil {
		return Identity{}, fmt.Errorf("publish volume identity: %w", err)
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
	return seed, nil
}

func readIdentity(path string) (Identity, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Identity{}, err
	}
	var id Identity
	if err := json.Unmarshal(body, &id); err != nil {
		return Identity{}, fmt.Errorf("parse %s: %w", path, err)
	}
	return id, nil
}
