"use strict";

const $ = (id) => document.getElementById(id);
const COLORS = ["blue", "orange", "green", "purple"];

let pending = null; // image blob chosen from the file picker or the webcam
let stream = null;

const show = (v) => (v === undefined || v === null || v === "" ? "—" : String(v));

function fmtBytes(n) {
  if (typeof n !== "number" || isNaN(n)) return "—";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return `${i === 0 ? n : n.toFixed(1)} ${units[i]}`;
}

function fmtTime(s) {
  if (!s) return "—";
  const d = new Date(s);
  return isNaN(d.getTime()) ? s : d.toLocaleString();
}

// Two clusters look visibly different during a failover.
function bannerClass(name) {
  let h = 0;
  for (const ch of String(name)) h = (h * 31 + ch.charCodeAt(0)) >>> 0;
  return COLORS[h % COLORS.length];
}

function setTile(id, state, main, sub) {
  const tile = $(id);
  tile.className = "tile " + (state || "");
  tile.querySelector(".tile-main").textContent = main;
  tile.querySelector(".tile-sub").textContent = sub || "";
}

function el(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text !== undefined) n.textContent = text;
  return n;
}

function setMsg(text, cls) {
  const m = $("msg");
  m.className = "hint " + (cls || "");
  m.textContent = text || "";
}

// ---- Info panel ----

const lines = (...parts) => parts.filter(Boolean).join("\n");

function renderInfo(info) {
  const id = info.identity || {};

  $("banner").className = "banner " + bannerClass(info.cluster_name);
  $("conn-name").textContent = show(info.cluster_name);
  $("conn-pod").textContent = show(info.pod_name);
  $("footer").textContent = (info.in_cluster ? "in cluster" : "local run") + " · data " + show(info.data_path);

  setTile("tile-cluster", info.in_cluster ? "ok" : "warn",
    info.in_cluster ? show(info.cluster_name) : "Not in Kubernetes",
    info.in_cluster ? "cluster id " + show(info.cluster_id) : "local run: no Kubernetes API");

  setTile("tile-pod", info.in_cluster ? "ok" : "warn", show(info.pod_name), lines(
    `ns ${show(info.pod_namespace)}`,
    `node ${show(info.pod_node)}`,
    `ip ${show(info.pod_ip)}`));

  // The birth certificate lives in the volume tile: same volume, maybe a new cluster.
  setTile("tile-volume", info.pvc ? (info.pv ? "ok" : "warn") : "err", show(info.pvc), lines(
    `pv ${show(info.pv)} · csi.volumeHandle ${show(info.pv_handle)}`,
    `pvc uid ${show(info.pvc_uid)}`,
    [info.storage_class, info.capacity, info.pvc_created && "created " + fmtTime(info.pvc_created)]
      .filter(Boolean).join(" · "),
    info.restored_from && "restored from " + info.restored_from,
    `born ${fmtTime(id.created_at)} on cluster ${show(id.created_on_cluster)} · volume ${show(id.volume_id)}`));

  setTile("tile-disk", info.disk_error ? "err" : "ok",
    `${show(info.photos)} ${info.photos === 1 ? "photo" : "photos"}`, lines(
      `${fmtBytes(info.photo_bytes)} of images`,
      `${fmtBytes(info.used_bytes)} used · ${fmtBytes(info.free_bytes)} free of ${fmtBytes(info.total_bytes)}`,
      info.disk_error));

  const bornElsewhere = id.created_on_cluster_id && info.cluster_id && id.created_on_cluster_id !== info.cluster_id;
  $("moved").hidden = !bornElsewhere;
  if (bornElsewhere) {
    $("moved").textContent = `This volume was born on cluster ${id.created_on_cluster} ` +
      `and is now mounted on cluster ${show(info.cluster_name)}.`;
  }

  const errs = info.errors || [];
  $("errors").hidden = !errs.length;
  if (errs.length) $("errors").textContent = "Lookup errors: " + errs.join(" · ");
}

async function loadInfo() {
  try {
    const res = await fetch("/api/info", { cache: "no-store" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    renderInfo(await res.json());
  } catch (e) {
    $("banner").className = "banner lost";
    $("conn-name").textContent = "waiting for the app";
    $("errors").textContent = "Info unavailable: " + e.message;
    $("errors").hidden = false;
  }
}

// ---- Gallery ----

function photoCard(p) {
  const img = el("img");
  img.src = "/api/photos/" + encodeURIComponent(p.id) + "/image";
  img.alt = p.comment;
  img.loading = "lazy";

  const prov = p.provenance || {};
  const badge = el("span", "badge " + (p.verified ? "ok" : "bad"),
    p.verified ? "✓ sha256 verified" : "✗ checksum mismatch");
  const meta = el("div", "photo-meta");
  meta.append(badge, el("span", "", `${p.author || "anonymous"} \u00b7 ${fmtTime(p.created_at)} \u00b7 ${fmtBytes(p.size)}`));

  const body = el("div", "photo-body");
  body.append(
    el("p", "photo-comment", p.comment),
    el("div", "photo-prov", `written on ${show(prov.cluster)} / pod ${show(prov.pod)}` +
      (prov.pvc ? ` / pvc ${prov.pvc}` : "")),
    meta);

  const li = el("li", "photo");
  li.append(img, body);
  return li;
}

async function loadPhotos() {
  try {
    const res = await fetch("/api/photos", { cache: "no-store" });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const list = (await res.json()).photos || [];
    $("photos").replaceChildren(...list.map(photoCard));
    $("empty").hidden = list.length > 0;
    $("count").textContent = String(list.length);
  } catch (e) {
    setMsg("Could not load the journal: " + e.message, "err");
  }
}

// ---- Capture ----

function setPreview(blob) {
  pending = blob || null;
  $("preview").hidden = !blob;
  if (blob) $("preview-img").src = URL.createObjectURL(blob);
  else $("preview-img").removeAttribute("src");
}

function stopCamera() {
  if (stream) for (const track of stream.getTracks()) track.stop();
  stream = null;
  $("video").hidden = true;
  $("btn-snap").hidden = true;
}

$("btn-photo").addEventListener("click", () => $("file").click());
$("file").addEventListener("change", () => $("file").files[0] && setPreview($("file").files[0]));
$("btn-clear").addEventListener("click", () => setPreview(null));

// getUserMedia needs a secure context; the file picker works over plain HTTP.
if (window.isSecureContext && navigator.mediaDevices) {
  $("btn-cam").hidden = false;
}
$("btn-cam").addEventListener("click", async () => {
  try {
    stream = await navigator.mediaDevices.getUserMedia({ video: { facingMode: "environment" }, audio: false });
    $("video").srcObject = stream;
    $("video").hidden = false;
    $("btn-snap").hidden = false;
    setMsg("Camera live · press Snap", "");
  } catch (e) {
    setMsg("Camera unavailable: " + e.message, "err");
  }
});
$("btn-snap").addEventListener("click", () => {
  const video = $("video");
  if (!video.videoWidth) return;
  const canvas = document.createElement("canvas");
  canvas.width = video.videoWidth;
  canvas.height = video.videoHeight;
  canvas.getContext("2d").drawImage(video, 0, 0);
  canvas.toBlob((blob) => {
    if (blob) setPreview(blob);
    stopCamera();
  }, "image/jpeg", 0.9);
});

$("form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  if (!pending) {
    setMsg("Take or choose a photo first", "err");
    return;
  }
  const form = new FormData();
  form.append("photo", pending, "photo");
  form.append("comment", $("comment").value);
  form.append("author", $("author").value);
  const btn = $("btn-submit");
  btn.disabled = true;
  setMsg("Saving to the volume…", "");
  try {
    const res = await fetch("/api/photos", { method: "POST", body: form });
    const body = await res.json().catch(() => null);
    if (!res.ok) throw new Error((body && body.error) || `HTTP ${res.status}`);
    $("comment").value = "";
    $("file").value = "";
    setPreview(null);
    setMsg("Saved ✓", "ok");
    loadPhotos();
    loadInfo();
  } catch (e) {
    setMsg(e.message, "err");
  } finally {
    btn.disabled = false;
  }
});

loadInfo();
loadPhotos();
setInterval(loadInfo, 5000); // the journal only changes through this page's own actions
