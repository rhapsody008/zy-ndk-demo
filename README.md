# NDK Photo Journal

A tiny demo app for **Nutanix Data Services for Kubernetes (NDK)**. You keep a photo journal on a volume. The
volume is snapshotted and restored or replicated to a second NKP cluster, and the app proves what happened: the
photos survive, the checksums still match, the pod and PVC/PV are new, and the volume remembers which cluster it was
born on.

Everything is one Go binary with the UI embedded. No database, no dependencies beyond the Go standard library.

## What the screen shows

| Tile | Source |
|---|---|
| **Cluster** | `cluster.x-k8s.io/cluster-name` on the node, `CLUSTER_NAME` as fallback, the `kube-system` namespace UID as cluster ID |
| **Pod** | Downward-API env (`POD_NAME`, `POD_NAMESPACE`, `POD_IP`, `NODE_NAME`) |
| **Volume** | the pod's PVC mounted at `DATA_DIR` → PVC name, UID, storage class, capacity, creation timestamp, `dataSource`/`dataSourceRef` → "restored from VolumeSnapshot/…", the PV name and its `csi.volumeHandle`, and the birth certificate from `.volume-id.json` (volume id, born-at, cluster, pod, PVC UID) |
| **Disk** | `statfs` of `DATA_DIR`, photo count and total bytes |

When the cluster ID differs from the one in `.volume-id.json`, the banner is a different colour and a callout says
*"This volume was born on cluster A and is now mounted on cluster B"*. The banner colour is a hash of the cluster
name, so the two clusters are visibly different. Capturing the birth record on a volume that is later restored or
replicated elsewhere is the point of the demo.

Every Kubernetes lookup is non-fatal: what cannot be read is reported in the `errors` list and shows as `—`. Outside
a cluster the app still runs and says "not running in Kubernetes".

## Data layout

```
/data/.volume-id.json              birth certificate, created once, never overwritten
/data/photos/<id>.jpg              the image (exact bytes, extension from the sniffed content type)
/data/photos/<id>.json             metadata: comment, author, size, sha256, created_at, provenance
```

`<id>` is `20260201T101500.123456789Z-ab12cd34`: a UTC timestamp plus random hex, so ids sort by time. The image is
written first, the metadata last, both through a temp file + `fsync` + rename. A metadata file therefore means a
complete record, and images without metadata (or `*.tmp` leftovers) are ignored. Only the sha256 of the bytes is
stored; `GET /api/photos` rehashes every image (reusing the last result while a file is unchanged) and returns
`verified` — that is how a bad restore or a half-copied volume becomes visible.

Provenance stored per photo: cluster, cluster ID, node, pod, PVC, PVC UID, PV. That is the "written on cluster A /
pod journal-xyz" line under each photo. Photos cannot be deleted from the app: the journal is append-only, so a
snapshot always keeps everything.

## Run locally

```sh
make run            # DATA_DIR=./data, http://localhost:8080
```

No `KUBERNETES_SERVICE_HOST`, so the cluster tiles stay empty. Uploads, checksums, the gallery and the birth
certificate all work.

Rehearse a restore without a cluster: `CLUSTER_NAME` stands in for the cluster identity when running locally.

```sh
make run DATA_DIR=./data-a PORT=8080 CLUSTER_NAME=cluster-a   # take a few photos, then Ctrl-C
cp -R data-a data-b                                         # the "snapshot + restore"
make run DATA_DIR=./data-b PORT=8081 CLUSTER_NAME=cluster-b   # different banner, same photos, "born on cluster-a"
```

## Build and push the image

```sh
make docker-build              # ghcr.io/rhapsody008/zy-ndk-demo:<version> and :latest, local arch
make docker-push               # buildx --platform linux/amd64,linux/arm64 --push
IMAGE=ghcr.io/you/zy-ndk-demo make docker-push
```

## Deploy

```sh
kubectl apply -f deploy/k8s/cluster.yaml --kubeconfig ~/.kube/cluster-a.conf   # namespace + cluster-scoped RBAC
kubectl apply -f deploy/k8s/app.yaml --kubeconfig ~/.kube/cluster-a.conf       # SA, Role, PVC, Deployment, Service, Ingress
# Traefik EXTERNAL-IP: namespace kommander on the management cluster, the workspace namespace on a workload cluster
kubectl get svc -A -l app.kubernetes.io/name=traefik --kubeconfig ~/.kube/cluster-a.conf
open https://<traefik-ip>/ndkdemo/
```

The app is exposed by a path-only Ingress (`/ndkdemo`, class `kommander-traefik`, TLS with Traefik's default
certificate) and serves under that prefix itself (`BASE_PATH=/ndkdemo`; keep the two in sync). Over HTTPS the webcam button
appears (some browsers still block the camera after a certificate warning). Locally `BASE_PATH` is unset and the app serves at `/`.

The PVC in `deploy/k8s/app.yaml` uses `nutanix-volume-iscsi`, created by `deploy/k8s/cluster.yaml` (iSCSI-attached; NDK sync
replication rejects hypervisor-attached volumes, which the NKP default `nutanix-volume` may use). Set its `storageContainer`.
The PVC is `ReadWriteOnce`, so the Deployment is `replicas: 1` with `strategy: Recreate`.

Cluster-scoped RBAC (`nodes`, `persistentvolumes`, `namespaces`) is **not** part of an NDK application snapshot, so
`deploy/k8s/cluster.yaml` must be applied on **both** clusters. Everything in `deploy/k8s/app.yaml` is captured by the
application selector `app.kubernetes.io/name: ndk-photo-journal`.

## Demo script

1. **Cluster A**: deploy, take 2–3 photos with comments. Note the banner colour, the cluster name, the PVC UID and
   the PV name in the volume tile.
2. **Create the NDK application and a snapshot**:

   ```sh
   kubectl apply -f deploy/ndk/application.yaml -f deploy/ndk/snapshot.yaml --kubeconfig ~/.kube/cluster-a.conf
   kubectl -n ndk-demo get application,applicationsnapshot
   ```

   Check the field names against the installed CRD first (`kubectl explain application.dataservices.nutanix.com
   --recursive`) — they differ between NDK versions. Wait for the snapshot to be Ready.
3. **Restore on cluster B** (or replicate the application by adding B as a Remote / replication target in the NDK
   UI). On B, pre-create only the namespace and the cluster-scoped RBAC, which the snapshot does not carry
   (`kubectl apply -f deploy/k8s/cluster.yaml`).
   Do not apply `deploy/k8s/app.yaml` on B: NDK restores the PVC, Deployment, Service and namespaced RBAC itself.
4. **Open cluster B**: a different banner colour, a different pod, a different PVC UID and PV with the same
   `volumeHandle` story, the same photos with `✓ sha256 verified`, and the callout *"This volume was born on cluster
   A and is now mounted on cluster B"*. Upload another photo on B and it carries B's cluster name in its provenance.

Next step not included here: NDK replication (`Remote`, `ReplicationTarget`, replication plans). Snapshot + restore
is enough to tell the story; add replication objects once your NDK version's CRDs are confirmed.

## Notes

- **Webcam** (`getUserMedia`) needs a secure context: HTTPS at the ingress. The **Take photo** button uses
  `<input type="file" accept="image/*" capture="environment">`, which works on phones over plain HTTP.
- Uploads are limited to 10 MB and must sniff as JPEG, PNG, WebP or GIF.
- `/healthz` is liveness; `/readyz` checks that `DATA_DIR` is writable.
- The app never writes outside `DATA_DIR`, and the container runs with a read-only root filesystem as UID 65532.
