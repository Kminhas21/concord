//go:build !windows

// controller-runtime v0.25 envtest does not compile on Windows (upstream
// signalProcess redeclared); the Linux gate runs these.

package operator_test

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Kminhas21/concord/api/v1alpha1"
	"github.com/Kminhas21/concord/internal/operator/testenv"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func newTC(name string) *v1alpha1.TeamCoordinator {
	return &v1alpha1.TeamCoordinator{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec:       v1alpha1.TeamCoordinatorSpec{Repo: "github.com/acme/app"},
	}
}

func TestTeamCoordinatorAPI(t *testing.T) {
	_, c := testenv.Start(t)
	ctx := context.Background()

	t.Run("minimal CR accepted with defaults", func(t *testing.T) {
		tc := newTC("minimal")
		if err := c.Create(ctx, tc); err != nil {
			t.Fatal(err)
		}
		var got v1alpha1.TeamCoordinator
		if err := c.Get(ctx, client.ObjectKeyFromObject(tc), &got); err != nil {
			t.Fatal(err)
		}
		s := got.Spec
		if s.Replicas != 1 || s.IntentTTL.Duration != 600*time.Second || s.Auth.Mode != "token" ||
			s.DataStore.Persistence || s.DataStore.Storage.String() != "1Gi" {
			t.Fatalf("defaults not filled: %+v", s)
		}
	})

	t.Run("replicas 0 rejected", func(t *testing.T) {
		// replicas is omitempty+default, so a typed 0 would be defaulted; send it raw.
		raw := map[string]any{"apiVersion": "concord.kminhas21.github.io/v1alpha1", "kind": "TeamCoordinator",
			"metadata": map[string]any{"name": "zero", "namespace": "default"},
			"spec":     map[string]any{"repo": "r", "replicas": 0}}
		if err := c.Create(ctx, unstructuredOf(raw)); !apierrors.IsInvalid(err) {
			t.Fatalf("replicas: 0: want Invalid, got %v", err)
		}
	})

	t.Run("auth.mode mtls rejected", func(t *testing.T) {
		tc := newTC("mtls")
		tc.Spec.Auth.Mode = "mtls"
		if err := c.Create(ctx, tc); !apierrors.IsInvalid(err) {
			t.Fatalf("auth.mode mtls: want Invalid, got %v", err)
		}
	})

	t.Run("intentTTL must be a positive duration", func(t *testing.T) {
		for _, tt := range []struct {
			ttl string
			ok  bool
		}{{"banana", false}, {"0s", false}, {"-5s", false}, {"90s", true}} {
			raw := map[string]any{"apiVersion": "concord.kminhas21.github.io/v1alpha1", "kind": "TeamCoordinator",
				"metadata": map[string]any{"name": "ttl-" + strings.NewReplacer("-", "m", "0", "z").Replace(tt.ttl), "namespace": "default"},
				"spec":     map[string]any{"repo": "r", "intentTTL": tt.ttl}}
			err := c.Create(ctx, unstructuredOf(raw))
			if tt.ok && err != nil {
				t.Errorf("intentTTL %q: want accepted, got %v", tt.ttl, err)
			}
			if !tt.ok && !apierrors.IsInvalid(err) {
				t.Errorf("intentTTL %q: want Invalid, got %v", tt.ttl, err)
			}
		}
	})

	t.Run("persistence immutable, replicas mutable", func(t *testing.T) {
		tc := newTC("immut")
		if err := c.Create(ctx, tc); err != nil {
			t.Fatal(err)
		}
		tc.Spec.Replicas = 3
		if err := c.Update(ctx, tc); err != nil {
			t.Fatalf("replicas change rejected: %v", err)
		}
		tc.Spec.DataStore.Persistence = true
		err := c.Update(ctx, tc)
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "dataStore.persistence/storage are immutable") {
			t.Fatalf("want immutability rejection, got %v", err)
		}
	})

	t.Run("storage immutable", func(t *testing.T) {
		tc := newTC("immut-storage")
		if err := c.Create(ctx, tc); err != nil {
			t.Fatal(err)
		}
		q := resource.MustParse("5Gi")
		tc.Spec.DataStore.Storage = &q
		err := c.Update(ctx, tc)
		if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "dataStore.persistence/storage are immutable") {
			t.Fatalf("want immutability rejection, got %v", err)
		}
	})
}

func TestTeamCoordinatorNames(t *testing.T) {
	cfg, c := testenv.Start(t)
	startManager(t, asOperator(t, cfg, c))
	ctx := context.Background()
	longest := strings.Repeat("a", 42)

	for what, name := range map[string]string{
		"digit-leading": "1team",
		"dotted":        "team.a",
		"too long":      longest + "a",
	} {
		t.Run(what+" name rejected", func(t *testing.T) {
			err := c.Create(ctx, newTC(name))
			if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "metadata.name must start with a letter, contain only lowercase letters, digits and '-', and be at most 42 characters") {
				t.Fatalf("name %q: want Invalid with a clear message, got %v", name, err)
			}
		})
	}

	t.Run("longest accepted name reconciles every child", func(t *testing.T) {
		if err := c.Create(ctx, newTC(longest)); err != nil {
			t.Fatal(err)
		}
		for _, child := range []struct {
			obj    client.Object
			suffix string
		}{
			{&appsv1.StatefulSet{}, "-dragonfly"}, {&corev1.Service{}, "-dragonfly"}, {&networkingv1.NetworkPolicy{}, "-dragonfly"},
			{&appsv1.Deployment{}, "-concord"}, {&corev1.Service{}, "-concord"}, {&corev1.Secret{}, "-token"},
		} {
			eventually(t, fmt.Sprintf("%T %s", child.obj, child.suffix), func() bool {
				return c.Get(ctx, client.ObjectKey{Namespace: "default", Name: longest + child.suffix}, child.obj) == nil
			})
		}
		// envtest runs no StatefulSet controller, so check the label it would put on
		// the pod: "<statefulset>-<hash>", the hash being a uint32 in decimal. One
		// more character must not fit, or 42 is not the true maximum.
		label := longest + "-dragonfly-" + strings.Repeat("9", len(fmt.Sprint(uint32(math.MaxUint32))))
		if errs := validation.IsValidLabelValue(label); len(errs) != 0 {
			t.Errorf("controller-revision-hash %q: %v", label, errs)
		}
		if errs := validation.IsValidLabelValue("a" + label); len(errs) == 0 {
			t.Error("a longer name would fit too; raise the limit")
		}
	})
}

func unstructuredOf(m map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: m}
}
