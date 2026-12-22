// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addons

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// rbacServer is an API server for an identity bound to docs/rbac.yaml: it
// serves the kinds an uninstall deletes, holds one claim, and refuses to
// list ServiceAccounts.
type rbacServer struct {
	deleted []string
	mu      sync.Mutex
}

func (s *rbacServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	resources := func(gv string, rs ...[2]string) map[string]any {
		list := make([]map[string]any, 0, len(rs))
		for _, r := range rs {
			list = append(list, map[string]any{
				"name": r[0], "kind": r[1], "namespaced": true, "verbs": []string{"list", "delete"},
			})
		}
		return map[string]any{"kind": "APIResourceList", "groupVersion": gv, "resources": list}
	}
	group := func(name string) map[string]any {
		v := map[string]any{"groupVersion": name + "/v1", "version": "v1"}
		return map[string]any{"name": name, "versions": []any{v}, "preferredVersion": v}
	}
	p := r.URL.Path
	switch {
	case p == "/api":
		write(map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
	case p == "/apis":
		write(map[string]any{
			"kind": "APIGroupList", "apiVersion": "v1",
			"groups": []any{group("apps"), group("cert-manager.io")},
		})
	case p == "/api/v1":
		write(resources("v1", [2]string{"services", "Service"}, [2]string{"configmaps", "ConfigMap"},
			[2]string{"secrets", "Secret"}, [2]string{"serviceaccounts", "ServiceAccount"},
			[2]string{"persistentvolumeclaims", "PersistentVolumeClaim"}))
	case p == "/apis/apps/v1":
		write(resources("apps/v1", [2]string{"statefulsets", "StatefulSet"}, [2]string{"deployments", "Deployment"}))
	case p == "/apis/cert-manager.io/v1":
		write(resources("cert-manager.io/v1", [2]string{"certificates", "Certificate"}, [2]string{"issuers", "Issuer"}))
	case strings.HasSuffix(p, "/serviceaccounts"):
		e := apierrors.NewForbidden(
			schema.GroupResource{Resource: "serviceaccounts"},
			"",
			errors.New("not in docs/rbac.yaml"),
		)
		w.WriteHeader(int(e.ErrStatus.Code))
		write(e.ErrStatus)
	case r.Method == http.MethodDelete:
		s.deleted = append(s.deleted, p)
		write(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
	case strings.HasSuffix(p, "/persistentvolumeclaims") && strings.Contains(r.URL.RawQuery, "rds"):
		write(map[string]any{"kind": "PersistentVolumeClaimList", "apiVersion": "v1", "items": []any{
			map[string]any{
				"apiVersion": "v1", "kind": "PersistentVolumeClaim",
				"metadata": map[string]any{"name": "data-rds-db-0", "namespace": "team-a"},
			},
		}})
	default:
		write(map[string]any{"kind": "List", "apiVersion": "v1", "items": []any{}})
	}
}

// An identity bound to docs/rbac.yaml may not list ServiceAccounts, which
// only a kind-compose project's install makes: uninstall skips them, says
// so, and still deletes the rest, the volumes last (kind-aws#115).
func TestUninstallWithoutServiceAccountRights(t *testing.T) {
	t.Parallel()
	s := &rbacServer{}
	srv := httptest.NewServer(s)
	defer srv.Close()
	c, err := leaseServerClient(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := deleteOwned(context.Background(), &out, c, "team-a"); err != nil {
		t.Fatalf("deleteOwned: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "skipped ServiceAccounts") {
		t.Errorf("the skip was not reported:\n%s", out.String())
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.deleted, "/api/v1/namespaces/team-a/persistentvolumeclaims/data-rds-db-0") {
		t.Errorf("the claim was not deleted: %v", s.deleted)
	}
}
