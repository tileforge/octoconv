// Command standalone prepares only the bundled local deployment.
package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/tileforge/octoconv/internal/audit"
	"github.com/tileforge/octoconv/internal/backups"
	"github.com/tileforge/octoconv/internal/db"
	"github.com/tileforge/octoconv/internal/workerinstall"
	"github.com/tileforge/octoconv/internal/workerproto"
)

//go:embed manifests/*.json
var manifests embed.FS

type worker struct {
	role, family, file string
}

// One identity per capability, including the four CAD stacks. The deployment
// never accepts paths or manifest bytes from an enrolling worker.
var catalog = []worker{
	{"archive", "archive", "manifest-archive-zip.json"},
	{"image", "image", "manifest-image-convert.json"},
	{"document", "document", "manifest-document-convert.json"},
	{"imagepdf", "imagepdf", "manifest-imagepdf.json"},
	{"antivirus", "antivirus", "manifest-antivirus.json"},
	{"diagram", "diagram", "manifest-diagram.json"},
	{"tabular", "tabular", "manifest-tabular.json"},
	{"ocr-searchable", "ocr", "manifest-ocr-searchable.json"},
	{"docparse", "docparse", "manifest-docparse.json"},
	{"caddraw-diff", "cad", "manifest-caddraw-diff.json"},
	{"cad-drawing", "cad", "manifest-cad-drawing.json"},
	{"cad-fingerprint", "cad", "manifest-cad-fingerprint.json"},
	{"cad-repair", "cad", "manifest-cad-repair.json"},
	{"cad-diff", "cad", "manifest-cad-diff.json"},
	{"cad-convert", "cad", "manifest-cad-convert.json"},
	{"cad-render", "cad", "manifest-cad-render.json"},
	{"caddraw-convert", "cad", "manifest-caddraw-convert.json"},
	{"caddraw-render", "cad", "manifest-caddraw-render.json"},
	{"audio", "audio", "manifest-audio-convert.json"},
	{"av", "av", "manifest-av-convert.json"},
	{"html", "html", "manifest-html-convert.json"},
	{"ocr", "ocr", "manifest-ocr-convert.json"},
	{"pandoc", "pandoc", "manifest-pandoc-convert.json"},
	{"probe", "probe", "manifest-probe-sanitize.json"},
	{"tectonic", "tectonic", "manifest-tectonic-convert.json"},
	{"image-cutout", "image", "manifest-image-cutout.json"},
	{"image-optimize", "image", "manifest-image-optimize.json"},
	{"image-render", "image", "manifest-image-render.json"},
	{"av-optimize", "av", "manifest-av-optimize.json"},
	{"av-render", "av", "manifest-av-render.json"},
	{"av-storyboard", "av", "manifest-av-storyboard.json"},
	{"document-optimize", "document", "manifest-document-optimize.json"},
	{"document-render", "document", "manifest-document-render.json"},
	{"document-template", "document", "manifest-document-template.json"},
	{"document-pdf", "document", "manifest-document-pdf.json"},
	{"html-render", "html", "manifest-html-render.json"},
	{"ocr-render", "ocr", "manifest-ocr-render-standalone.json"},
	{"pandoc-render", "pandoc", "manifest-pandoc-render-standalone.json"},
	{"tectonic-render", "tectonic", "manifest-tectonic-render.json"},
}

// Only CAD's model and drawing stacks share a profile. Other preview
// profiles have independent identities and are enabled by role name.
func (w worker) profile() string {
	switch w.role {
	case "cad-convert", "cad-render", "caddraw-convert", "caddraw-render":
		return w.family
	}
	return w.role
}

func selected(profiles string) ([]worker, error) {
	enabled := map[string]bool{"archive": true}
	for _, v := range strings.Split(profiles, ",") {
		// The optional web UI shares COMPOSE_PROFILES but has no worker identity.
		if name := strings.TrimSpace(v); name != "" && name != "ui" {
			enabled[name] = true
		}
	}
	var result []worker
	for _, w := range catalog {
		if enabled[w.profile()] {
			result = append(result, w)
		}
	}
	for _, w := range result {
		delete(enabled, w.profile())
	}
	if len(enabled) > 0 {
		return nil, fmt.Errorf("unknown standalone worker profile: %v", enabled)
	}
	return result, nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) == 4 && os.Args[1] == "installer-gate" {
		err := installerGate(ctx, os.Args[2], os.Args[3])
		if errors.Is(err, errPackageBusy) {
			fmt.Println("busy")
			return
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("ok")
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "backup-bridge" {
		if err := workerinstall.BridgeTo(ctx, backups.Socket); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "installer-bridge" {
		if err := workerinstall.Bridge(ctx); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "worker" {
		if err := workerCommand(ctx, os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "revoke-cert" {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := revokeLeaf(audit.CLI(ctx), os.Stdin); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "revoke" {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := revoke(ctx, os.Args[2]); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) != 2 {
		log.Fatal("usage: standalone init|renew|configure|revoke ROLE")
	}
	workers, err := selected(os.Getenv("WORKER_PROFILES"))
	if err != nil {
		log.Fatal(err)
	}
	remote, workers, err := deployment(workers, os.Getenv("WORKER_PUBLIC_HOST"), os.Getenv("REMOTE_WORKERS"))
	if err != nil {
		log.Fatal(err)
	}
	owner := owners{app: nobody, appGID: nobody, store: minioUser, remote: remote}
	switch os.Args[1] {
	case "init":
		err = owner.provision("/provision", workers, time.Now(), true)
	case "renew":
		if remote.host == "" {
			err = owner.runRenewal(ctx, "/provision", workers)
		} else {
			err = owner.serveIssuer(ctx, workers)
		}
	case "enroll":
		err = serveGateway(ctx, remote.host)
	case "configure":
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		err = configure(ctx, workers)
	default:
		err = errors.New("invalid standalone command")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func revoke(ctx context.Context, role string) error {
	for _, w := range catalog {
		if w.role != role {
			continue
		}
		id, _, err := approvedFiles("/identity", w)
		if err != nil {
			return err
		}
		pool, err := db.Connect(ctx)
		if err != nil {
			return err
		}
		defer pool.Close()
		if err = workerproto.NewRepo(pool).RevokeWorker(audit.CLI(ctx), id); err != nil {
			return err
		}
		log.Printf("revoked all certificates and sessions for %s (%s)", role, id)
		return nil
	}
	return errors.New("unknown worker role")
}

func configure(ctx context.Context, workers []worker) error {
	pool, err := db.Connect(ctx)
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	store, err := minio.New(os.Getenv("S3_ENDPOINT"), &minio.Options{
		Creds:  credentials.NewStaticV4(os.Getenv("S3_ACCESS_KEY"), os.Getenv("S3_SECRET_KEY"), ""),
		Secure: true,
	})
	if err != nil {
		return err
	}
	bucket := os.Getenv("S3_BUCKET")
	for {
		exists, e := store.BucketExists(ctx, bucket)
		if e == nil {
			if !exists {
				if e = store.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); e != nil {
					return fmt.Errorf("create bucket: %w", e)
				}
			}
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("storage not ready: %w", e)
		case <-time.After(time.Second):
		}
	}
	repo := workerproto.NewRepo(pool)
	active := make(map[uuid.UUID]bool)
	for _, w := range workers {
		id, body, err := approvedFiles("/identity", w)
		if err != nil {
			return err
		}
		if err := repo.ApproveInitial(ctx, id, body); err != nil {
			return fmt.Errorf("approve %s: %w", w.role, err)
		}
		active[id] = true
		log.Printf("configured %s (%s)", w.role, id)
	}
	// Limit reconciliation to the local catalog. Removing a profile stops
	// new admissions, while keeping its previous approval for reactivation.
	for _, w := range catalog {
		raw, e := os.ReadFile(filepath.Join("/identity", w.role+".id"))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		id, e := uuid.Parse(string(raw))
		if e != nil {
			return e
		}
		if err = repo.SetDispatch(ctx, id, active[id]); err != nil {
			return err
		}
	}
	return nil
}

// Existing approvals are immutable. Restarts and joins must retain the
// exact bytes approved for that identity, even after the default changes.
//
//go:embed cad-convert-v1.json
var cadConvertV1 []byte

//go:embed archive-zip-pack-v1.json
var archiveZipPackV1 []byte

func trustedManifest(w worker, installed []byte) ([]byte, error) {
	if w.role == "archive" && bytes.Equal(installed, archiveZipPackV1) {
		return archiveZipPackV1, nil
	}
	if w.role == "cad-convert" && bytes.Equal(installed, cadConvertV1) {
		return cadConvertV1, nil
	}
	trusted, err := manifests.ReadFile("manifests/" + w.file)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(trusted, installed) {
		return nil, fmt.Errorf("untrusted %s manifest", w.role)
	}
	return trusted, nil
}

func approvedFiles(root string, w worker) (uuid.UUID, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(root, w.role+".id"))
	if err != nil {
		return uuid.Nil, nil, err
	}
	id, err := uuid.Parse(string(raw))
	if err != nil || id.String() != string(raw) || id == uuid.Nil {
		return uuid.Nil, nil, fmt.Errorf("invalid %s identity", w.role)
	}
	installed, err := os.ReadFile(filepath.Join(root, "manifests", id.String(), "manifest.json"))
	if err != nil {
		return uuid.Nil, nil, err
	}
	trusted, err := trustedManifest(w, installed)
	if err != nil {
		return uuid.Nil, nil, err
	}
	return id, trusted, nil
}
