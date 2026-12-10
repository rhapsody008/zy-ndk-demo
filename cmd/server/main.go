// Command server runs the NDK Photo Journal demo app.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rhapsody008/zy-ndk-demo/internal/info"
	"github.com/rhapsody008/zy-ndk-demo/internal/kube"
	"github.com/rhapsody008/zy-ndk-demo/internal/photos"
	"github.com/rhapsody008/zy-ndk-demo/internal/server"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	dataDir := env("DATA_DIR", "/data")
	addr := ":" + env("PORT", "8080")

	store, err := photos.New(dataDir)
	if err != nil {
		log.Error("open photo store", "err", err)
		os.Exit(1)
	}
	kc, err := kube.InCluster()
	if err != nil {
		log.Warn("Kubernetes API not available, cluster facts will be partial", "err", err)
	}
	gatherer := &info.Gatherer{
		Kube:         kc,
		DataDir:      dataDir,
		PodName:      os.Getenv("POD_NAME"),
		PodNamespace: os.Getenv("POD_NAMESPACE"),
		PodIP:        os.Getenv("POD_IP"),
		NodeName:     os.Getenv("NODE_NAME"),
		ClusterName:  os.Getenv("CLUSTER_NAME"),
		PVCName:      os.Getenv("PVC_NAME"),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The birth certificate is written once, on the volume, at first start.
	bootCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	first := gatherer.Gather(bootCtx)
	cancel()
	for _, e := range first.Errors {
		log.Warn("startup lookup", "err", e)
	}
	identity, err := info.EnsureIdentity(dataDir, info.Identity{
		CreatedOnCluster:   first.ClusterName,
		CreatedOnClusterID: first.ClusterID,
		CreatedByPod:       first.PodName,
		CreatedOnPVCUID:    first.PVCUID,
	})
	if err != nil {
		log.Error("volume identity", "err", err)
		os.Exit(1)
	}

	basePath := strings.TrimRight("/"+strings.Trim(os.Getenv("BASE_PATH"), "/"), "/") // "" or "/ndkdemo"
	srv := &server.Server{BasePath: basePath, DataDir: dataDir, Log: log, Info: gatherer, Photos: store}
	hs := &http.Server{Addr: addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 2 * time.Minute, WriteTimeout: 2 * time.Minute}
	go func() {
		log.Info("listening", "addr", addr, "data_dir", dataDir, "version", version, "base_path", basePath, "cluster", first.ClusterName,
			"pod", first.PodName, "volume_id", identity.VolumeID, "born_on_cluster", identity.CreatedOnCluster)
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("listen", "err", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	log.Info("shutting down")
	shCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	_ = hs.Shutdown(shCtx)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
