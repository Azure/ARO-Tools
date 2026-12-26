// Copyright 2026 Microsoft Corporation
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package istio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"
)

func TestMigrateWorkloads_TagError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "aks-istio-system"}},
	)
	fakeClient.PrependReactor("get", "mutatingwebhookconfigurations", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("webhook API unavailable")
	})

	kubeClient := NewKubeClientFromInterface(fakeClient)
	opts := UpgradeOptions{Tag: "prod-stable", RolloutTimeout: time.Second, RolloutPollInterval: time.Millisecond}
	err := migrateWorkloads(context.Background(), kubeClient, opts, "asm-1-29")
	assert.ErrorContains(t, err, "failed to flip revision tag")
	assert.ErrorContains(t, err, "webhook API unavailable")
}

func TestMigrateWorkloads_RolloutError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "aks-istio-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-ns", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app-ns"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 0, ReadyReplicas: 0, ObservedGeneration: 1},
		},
	)

	kubeClient := NewKubeClientFromInterface(fakeClient)
	opts := UpgradeOptions{RolloutTimeout: 200 * time.Millisecond, RolloutPollInterval: 50 * time.Millisecond}
	err := migrateWorkloads(context.Background(), kubeClient, opts, "asm-1-29")
	assert.ErrorContains(t, err, "rollout convergence failed")
}

func TestMigrateWorkloads_LabelError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "aks-istio-system"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-ns", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
	)
	fakeClient.PrependReactor("patch", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("namespace patch forbidden")
	})

	kubeClient := NewKubeClientFromInterface(fakeClient)
	opts := UpgradeOptions{RolloutTimeout: time.Second, RolloutPollInterval: time.Millisecond}
	err := migrateWorkloads(context.Background(), kubeClient, opts, "asm-1-29")
	assert.ErrorContains(t, err, "failed to update namespace labels")
	assert.ErrorContains(t, err, "namespace patch forbidden")
}

func TestGetMeshNamespaces(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-ns", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other-ns", Labels: map[string]string{"team": "infra"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "mesh-ns", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
	))

	namespaces, err := kubeClient.GetMeshNamespaces(context.Background())
	require.NoError(t, err)
	assert.Len(t, namespaces, 2)
	revisions := []string{namespaces[0].RevisionLabel, namespaces[1].RevisionLabel}
	assert.ElementsMatch(t, []string{"asm-1-28", "asm-1-29"}, revisions)
}

func TestGetControlPlaneStatus(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "istiod-asm-1-28", Namespace: "aks-istio-system"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)},
			Status:     appsv1.DeploymentStatus{AvailableReplicas: 2},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "istiod-asm-1-29", Namespace: "aks-istio-system"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)},
			Status:     appsv1.DeploymentStatus{AvailableReplicas: 1},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "other-deploy", Namespace: "aks-istio-system"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{AvailableReplicas: 1},
		},
	))

	status, err := GetControlPlaneStatus(context.Background(), kubeClient)
	require.NoError(t, err)
	assert.Len(t, status, 2)
	assert.True(t, status[0].Ready)
	assert.Equal(t, "asm-1-28", status[0].Revision)
	assert.False(t, status[1].Ready)
	assert.Equal(t, "asm-1-29", status[1].Revision)
}

func TestGetIngressGatewayStatus(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: "aks-istio-ingressgateway-external", Namespace: "aks-istio-ingress"},
			Spec: corev1.ServiceSpec{
				Type:     corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{"app": "ingress"},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{{IP: "10.0.0.1"}},
				},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "ingress-pod-1", Namespace: "aks-istio-ingress", Labels: map[string]string{"app": "ingress"}},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "ingress-pod-2", Namespace: "aks-istio-ingress", Labels: map[string]string{"app": "ingress"}},
			Status:     corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}},
		},
	))

	statuses, err := GetIngressGatewayStatus(context.Background(), kubeClient)
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	assert.Equal(t, "10.0.0.1", statuses[0].ExternalIP)
	assert.Equal(t, 1, statuses[0].HealthyPods)
}

func TestEnsureIngressAnnotations(t *testing.T) {
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "aks-istio-ingressgateway-external", Namespace: "aks-istio-ingress"},
		Spec:       corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
	}
	fakeClient := fake.NewSimpleClientset(svc)
	kubeClient := NewKubeClientFromInterface(fakeClient)

	applied, err := EnsureIngressAnnotations(context.Background(), kubeClient, "my-rg", map[string]string{
		"aks-istio-ingressgateway-external": "my-pip",
	})
	require.NoError(t, err)
	assert.True(t, applied)

	updated, err := fakeClient.CoreV1().Services("aks-istio-ingress").Get(context.Background(), "aks-istio-ingressgateway-external", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "my-rg", updated.Annotations["service.beta.kubernetes.io/azure-load-balancer-resource-group"])
	assert.Equal(t, "my-pip", updated.Annotations["service.beta.kubernetes.io/azure-pip-name"])

	applied2, err := EnsureIngressAnnotations(context.Background(), kubeClient, "my-rg", map[string]string{
		"aks-istio-ingressgateway-external": "my-pip",
	})
	require.NoError(t, err)
	assert.False(t, applied2)
}

func TestExecuteRestart(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bare-pod", Namespace: "app-ns",
				Annotations: map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bare-pod-current", Namespace: "app-ns",
				Annotations: map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-29"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "owned-pod", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "web-rs", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "current-pod", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "api-rs", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-29"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "cache-0", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "cache", Kind: "StatefulSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "web-rs", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "web", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "api-rs", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "api", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app-ns"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "app-ns"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "app-ns"},
			Spec:       appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)},
		},
	)

	kubeClient := NewKubeClientFromInterface(fakeClient)

	result, err := executeRestart(context.Background(), kubeClient, "app-ns", "asm-1-29")
	require.NoError(t, err)

	assert.Contains(t, result.Restarted, "pod/bare-pod")
	assert.NotContains(t, result.Restarted, "pod/bare-pod-current")
	assert.Contains(t, result.Restarted, "deployment/web")
	assert.NotContains(t, result.Restarted, "deployment/api")
	assert.Contains(t, result.Restarted, "statefulset/cache")

	pods, err := fakeClient.CoreV1().Pods("app-ns").List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	for _, p := range pods.Items {
		assert.NotEqual(t, "bare-pod", p.Name, "stale bare pod should have been deleted")
	}
}

func TestExecuteRestart_DaemonSet(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "ds-pod", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "logging", Kind: "DaemonSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "ds-pod-current", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "logging", Kind: "DaemonSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-29"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "logging", Namespace: "app-ns"},
		},
	))

	result, err := executeRestart(context.Background(), kubeClient, "app-ns", "asm-1-29")
	require.NoError(t, err)
	assert.Contains(t, result.Restarted, "daemonset/logging")
}

func TestExecuteRestart_BareReplicaSet(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bare-rs-pod", Namespace: "app-ns",
				OwnerReferences: []metav1.OwnerReference{{Name: "orphan-rs", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: "orphan-rs", Namespace: "app-ns"},
		},
	)
	kubeClient := NewKubeClientFromInterface(fakeClient)

	result, err := executeRestart(context.Background(), kubeClient, "app-ns", "asm-1-29")
	require.NoError(t, err)
	assert.Contains(t, result.Restarted, "pod/bare-rs-pod", "bare RS pod should be deleted as orphan")

	pods, err := fakeClient.CoreV1().Pods("app-ns").List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	for _, p := range pods.Items {
		assert.NotEqual(t, "bare-rs-pod", p.Name, "bare RS pod should have been deleted")
	}
}

func TestExecuteRestartAllNamespaces(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-b", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		// ns-a: stale pod owned by deployment
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pod-a", Namespace: "ns-a",
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
				OwnerReferences: []metav1.OwnerReference{{Name: "rs-a", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "rs-a", Namespace: "ns-a",
				OwnerReferences: []metav1.OwnerReference{{Name: "deploy-a", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "deploy-a", Namespace: "ns-a"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
		},
		// ns-b: already current --no stale pods
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pod-b", Namespace: "ns-b",
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-29"}`},
				OwnerReferences: []metav1.OwnerReference{{Name: "rs-b", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
	))

	results, err := ExecuteRestartAllNamespaces(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)

	require.Len(t, results, 2, "should return a result per mesh namespace")

	var restarted int
	for _, r := range results {
		if r.Namespace == "ns-a" {
			assert.Contains(t, r.Restarted, "deployment/deploy-a")
		}
		restarted += len(r.Restarted)
	}
	assert.Equal(t, 1, restarted, "only ns-a had stale workloads to restart")
}

func TestExecuteRestartAllNamespaces_NoNamespaces(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset())

	results, err := ExecuteRestartAllNamespaces(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)
	assert.Empty(t, results, "no mesh namespaces should produce empty results")
}

func TestExecuteRestartAllNamespaces_PartialFailure(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-ok", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-fail", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		// ns-ok: stale bare pod (will succeed)
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "bare-ok", Namespace: "ns-ok",
				Annotations: map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		// ns-fail: stale pod owned by deployment that will fail to patch
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pod-fail", Namespace: "ns-fail",
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
				OwnerReferences: []metav1.OwnerReference{{Name: "rs-fail", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "rs-fail", Namespace: "ns-fail",
				OwnerReferences: []metav1.OwnerReference{{Name: "deploy-fail", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		// Intentionally no Deployment object for deploy-fail --patch will fail
	)

	fakeClient.PrependReactor("patch", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		pa := action.(k8stesting.PatchAction)
		if pa.GetNamespace() == "ns-fail" {
			return true, nil, fmt.Errorf("simulated patch failure")
		}
		return false, nil, nil
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	results, err := ExecuteRestartAllNamespaces(context.Background(), kubeClient, "asm-1-29")
	assert.Error(t, err, "should return aggregated error from ns-fail")
	assert.ErrorContains(t, err, "ns-fail")

	var foundOK bool
	for _, r := range results {
		if r.Namespace == "ns-ok" {
			foundOK = true
			assert.Contains(t, r.Restarted, "pod/bare-ok", "ns-ok restart should have succeeded")
		}
	}
	assert.True(t, foundOK, "successful namespace result should still be included")
}

func TestWaitForRollout_AllReady(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 2, ReadyReplicas: 2},
		},
		&appsv1.StatefulSet{
			ObjectMeta: metav1.ObjectMeta{Name: "cache", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.StatefulSetSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.StatefulSetStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 5*time.Second, 100*time.Millisecond)
	require.NoError(t, err)
}

func TestWaitForRollout_SkipsInjectFalse(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "no-sidecar", Namespace: "app-ns", Generation: 1},
			Spec: appsv1.DeploymentSpec{
				Replicas: ptr.To[int32](1),
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{
						Annotations: map[string]string{"sidecar.istio.io/inject": "false"},
					},
				},
			},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 5*time.Second, 100*time.Millisecond)
	require.NoError(t, err, "inject-false deployment should be skipped even when not ready")
}

func TestWaitForRollout_SkipsZeroReplicas(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "scaled-down", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](0)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 5*time.Second, 100*time.Millisecond)
	require.NoError(t, err, "zero-replica deployment should be skipped")
}

func TestWaitForRollout_DaemonSetReady(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "logging", Namespace: "app-ns", Generation: 1},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 3,
				UpdatedNumberScheduled: 3,
				NumberReady:            3,
			},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 5*time.Second, 100*time.Millisecond)
	require.NoError(t, err)
}

func TestWaitForRollout_DaemonSetStuck(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "logging", Namespace: "app-ns", Generation: 2},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 3,
				UpdatedNumberScheduled: 1,
				NumberReady:            1,
			},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 200*time.Millisecond, 50*time.Millisecond)
	assert.Error(t, err)
	assert.ErrorContains(t, err, "rollout did not converge in app-ns")
}

func TestWaitForRollout_Timeout(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck", Namespace: "app-ns", Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	))

	err := WaitForRollout(context.Background(), kubeClient, "app-ns", 200*time.Millisecond, 50*time.Millisecond)
	assert.Error(t, err)
	assert.ErrorContains(t, err, "rollout did not converge in app-ns")
}

func TestWaitForRollout_RetriesTransientListError(t *testing.T) {
	for _, tc := range []struct {
		resource string
		err      error
	}{
		{"deployments", apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)},
		{"statefulsets", apierrors.NewServiceUnavailable("apiserver unavailable")},
		{"daemonsets", apierrors.NewTooManyRequests("rate limited", 1)},
	} {
		t.Run(tc.resource, func(t *testing.T) {
			fakeClient := fake.NewSimpleClientset()
			listCalls := 0
			fakeClient.PrependReactor("list", tc.resource, func(action k8stesting.Action) (bool, runtime.Object, error) {
				listCalls++
				if listCalls == 1 {
					return true, nil, tc.err
				}
				return false, nil, nil
			})

			err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 5*time.Second, 50*time.Millisecond)
			require.NoError(t, err, "a transient %s list error should be retried within the rollout poll budget", tc.resource)
			assert.GreaterOrEqual(t, listCalls, 2, "expected a retry after the transient error")
		})
	}
}

func TestWaitForRollout_TimeoutAfterTransientErrorDoesNotBlameTransientError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError(
				"the server was unable to return a response in the time allotted, but may still be processing the request",
				0,
			)
		}
		return false, nil, nil
	})

	err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 300*time.Millisecond, 50*time.Millisecond)
	require.Error(t, err)
	assert.ErrorContains(t, err, "rollout did not converge in app-ns")
	assert.NotContains(t, err.Error(), "unable to return a response",
		"workload never became ready after the transient error cleared; the timeout should not blame the stale transient error")
}

func TestWaitForRollout_RetriesClientSideConnectionReset(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			// The shape client-go returns when the apiserver drops a connection.
			return true, nil, &url.Error{
				Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments",
				Err: fmt.Errorf("read tcp: %w", syscall.ECONNRESET),
			}
		}
		return false, nil, nil
	})

	err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 5*time.Second, 50*time.Millisecond)
	require.NoError(t, err, "a dropped connection should be retried within the rollout poll budget")
	assert.GreaterOrEqual(t, listCalls, 2, "expected a retry after the connection reset")
}

func TestWaitForRollout_RetriesRealMidResponseDisconnect(t *testing.T) {
	var deploymentCalls atomic.Int32
	emptyList := func(kind string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, err := fmt.Fprintf(w, `{"kind":%q,"apiVersion":"apps/v1","metadata":{},"items":[]}`, kind)
			assert.NoError(t, err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/apis/apps/v1/namespaces/app-ns/deployments", func(w http.ResponseWriter, r *http.Request) {
		if deploymentCalls.Add(1) == 1 {
			// Promise a body, send part of it, then drop the connection.
			// (assert, not require: this runs on the server's goroutine.)
			conn, buf, err := w.(http.Hijacker).Hijack()
			if !assert.NoError(t, err) {
				return
			}
			_, err = fmt.Fprint(buf, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{\"kind\":")
			assert.NoError(t, err)
			assert.NoError(t, buf.Flush())
			assert.NoError(t, conn.Close())
			return
		}
		emptyList("DeploymentList")(w, r)
	})
	mux.HandleFunc("/apis/apps/v1/namespaces/app-ns/statefulsets", emptyList("StatefulSetList"))
	mux.HandleFunc("/apis/apps/v1/namespaces/app-ns/daemonsets", emptyList("DaemonSetList"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	require.NoError(t, err)

	err = WaitForRollout(context.Background(), NewKubeClientFromInterface(client), "app-ns", 2*time.Second, 20*time.Millisecond)
	require.NoError(t, err, "a connection dropped mid-response should be retried, not abort the rollout")
	assert.GreaterOrEqual(t, deploymentCalls.Load(), int32(2))
}

func TestWaitForRollout_ParentContextDeadlineIsNotTransient(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		// Block like a real in-flight request, then fail with the shape client-go
		// returns when the caller's context expires mid-request.
		<-ctx.Done()
		return true, nil, &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: ctx.Err()}
	})

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 5*time.Second, 20*time.Millisecond)
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed to list deployments",
		"expiry of the parent upgrade context must abort the rollout, not be retried as an apiserver blip")
}

func TestTransientKubeAPIReason(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string // transient reason; "" means not transient
	}{
		{
			name: "timeout",
			err: apierrors.NewTimeoutError(
				"the server was unable to return a response in the time allotted, but may still be processing the request", 0),
			want: "Timeout",
		},
		{
			name: "server timeout",
			err:  apierrors.NewServerTimeout(schema.GroupResource{Resource: "deployments"}, "list", 0),
			want: "ServerTimeout",
		},
		{
			name: "too many requests",
			err:  apierrors.NewTooManyRequests("rate limited", 1),
			want: "TooManyRequests",
		},
		{
			name: "service unavailable",
			err:  apierrors.NewServiceUnavailable("apiserver unavailable"),
			want: "ServiceUnavailable",
		},
		{
			name: "internal error",
			err:  apierrors.NewInternalError(fmt.Errorf("etcd is having a moment")),
			want: "InternalError",
		},
		{
			name: "dial i/o timeout",
			err:  &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded},
			want: "net-timeout",
		},
		{
			name: "connection reset by peer",
			err:  fmt.Errorf("Get %q: %w", "https://apiserver/apis/apps/v1/deployments", syscall.ECONNRESET),
			want: "connection-reset",
		},
		{
			name: "connection refused",
			err:  fmt.Errorf("Get %q: %w", "https://apiserver/apis/apps/v1/deployments", syscall.ECONNREFUSED),
			want: "connection-refused",
		},
		{
			name: "unexpected EOF wrapped by fmt.Errorf",
			err:  fmt.Errorf("failed to list istiod deployments: %w", io.ErrUnexpectedEOF),
			want: "eof",
		},
		{
			name: "url.Error wrapping unexpected EOF",
			err:  &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: io.ErrUnexpectedEOF},
			want: "eof",
		},
		{
			name: "url.Error wrapping EOF",
			err:  &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: io.EOF},
			want: "eof",
		},
		{
			name: "http2 client connection lost",
			err:  &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: errors.New("http2: client connection lost")},
			want: "http2-connection-lost",
		},
		{
			name: "http2 GOAWAY",
			err:  errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR"),
			want: "eof",
		},
		{
			name: "TLS misconfiguration is not transient",
			err:  &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: errors.New("x509: certificate signed by unknown authority")},
		},
		{
			name: "context canceled is not transient",
			err:  context.Canceled,
		},
		{
			name: "url.Error wrapping context canceled is not transient",
			err:  &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: context.Canceled},
		},
		{
			name: "forbidden is not transient",
			err:  apierrors.NewForbidden(schema.GroupResource{Resource: "deployments"}, "web", fmt.Errorf("denied")),
		},
		{
			name: "plain error is not transient",
			err:  fmt.Errorf("connection reset"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reason, transient := transientKubeAPIReason(context.Background(), tt.err)
			assert.Equal(t, tt.want != "", transient)
			assert.Equal(t, tt.want, reason)
		})
	}

	t.Run("dead context makes any error fatal", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, transient := transientKubeAPIReason(ctx, apierrors.NewTimeoutError(
			"the server was unable to return a response in the time allotted", 0))
		assert.False(t, transient, "an error observed after the parent context expired must not be retried")
	})
}

func TestWaitForRollout_CallerTimeoutIsNotBlamedOnApiserver(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 5*time.Second, 50*time.Millisecond)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), "last error", "the caller's own timeout must not be blamed on the apiserver")
}

func TestWaitForRollout_PermanentErrorAtBudgetDeadlineIsReturned(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
		}
		time.Sleep(250 * time.Millisecond) // outlives the budget deadline
		return true, nil, fmt.Errorf("deployment list forbidden")
	})

	err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 200*time.Millisecond, 50*time.Millisecond)
	assert.ErrorContains(t, err, "failed to list deployments: deployment list forbidden")
}

func TestWaitForRollout_PermanentErrorAfterTransientIsNotBlamedOnTransientError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "app-ns", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
		}
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "deployments"}, "web", fmt.Errorf("denied"))
	})

	err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 5*time.Second, 50*time.Millisecond)
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed to list deployments")
	assert.ErrorContains(t, err, "is forbidden")
	assert.NotContains(t, err.Error(), "last error",
		"a permanent error that ends the wait must not carry the stale transient error as its last error")
}

func TestWaitForRollout_PersistentTransientErrorReportsLastError(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	start := time.Now()
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		// Like a real request: take time, so the final attempt outlives the budget, and
		// fail that attempt the way client-go does when its context expires.
		time.Sleep(60 * time.Millisecond)
		if time.Since(start) > 205*time.Millisecond {
			return true, nil, &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/deployments", Err: context.DeadlineExceeded}
		}
		return true, nil, apierrors.NewTimeoutError(
			"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
	})

	err := WaitForRollout(context.Background(), NewKubeClientFromInterface(fakeClient), "app-ns", 200*time.Millisecond, 50*time.Millisecond)
	require.Error(t, err)
	assert.ErrorContains(t, err, "rollout did not converge in app-ns")
	assert.ErrorContains(t, err, "workload state never observed")
	assert.ErrorContains(t, err, "last error: Timeout: the server was unable to return a response",
		"timeout error should surface the last transient apiserver error, not just context.DeadlineExceeded")
	assert.NotContains(t, err.Error(), "failed to list deployments",
		"the attempt that straddles the budget deadline must not be reported as a fatal list error")
}

func TestWaitForRollout_DedupesTransientErrorLogging(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError(
			"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
	})

	var mu sync.Mutex
	var transientLogLines int
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(args, "transient error listing deployments") {
			transientLogLines++
		}
	}, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 300*time.Millisecond, 50*time.Millisecond)
	require.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, transientLogLines,
		"identical transient errors should be logged exactly once")
}

func TestWaitForRollout_DedupesTransientErrorWithVaryingPort(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		// Each reconnect uses a new ephemeral port, so the message differs every poll.
		return true, nil, &url.Error{Op: "Get", URL: "https://apiserver/apis/apps/v1/namespaces/app-ns/deployments", Err: &net.OpError{
			Op: "read", Net: "tcp",
			Source: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 50000 + listCalls},
			Addr:   &net.TCPAddr{IP: net.IPv4(10, 0, 0, 2), Port: 443},
			Err:    os.NewSyscallError("read", syscall.ECONNRESET),
		}}
	})

	var mu sync.Mutex
	var transientLogLines int
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(args, "transient error listing deployments") {
			transientLogLines++
		}
	}, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 300*time.Millisecond, 50*time.Millisecond)
	require.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.GreaterOrEqual(t, listCalls, 3)
	assert.Equal(t, 1, transientLogLines,
		"the same reset condition should be logged once even though each error names a different local port")
}

func TestWaitForRollout_LogsSameReasonAtNewCallSite(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	reset := fmt.Errorf("read: %w", syscall.ECONNRESET)
	deploymentCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deploymentCalls++
		if deploymentCalls == 1 {
			return true, nil, reset
		}
		return false, nil, nil
	})
	fakeClient.PrependReactor("list", "statefulsets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, reset
	})

	var mu sync.Mutex
	var logged []string
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(args, "transient error listing") {
			logged = append(logged, args)
		}
	}, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 300*time.Millisecond, 50*time.Millisecond)
	require.Error(t, err)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, logged, 2, "the same reason at a different list call should be logged once per call site")
	assert.Contains(t, logged[0], "listing deployments")
	assert.Contains(t, logged[1], "listing statefulsets")
}

func TestWaitForRollout_LogsRecurringTransientErrorAfterCleanPoll(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		// Stuck, so the rollout keeps polling.
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck", Namespace: "app-ns", Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	)
	transientErr := apierrors.NewTimeoutError(
		"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
	listCalls := 0
	fakeClient.PrependReactor("list", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		// Polls: transient (logged), clean (re-arms dedup), same transient (logged again).
		if listCalls == 1 || listCalls == 3 {
			return true, nil, transientErr
		}
		return false, nil, nil
	})

	var mu sync.Mutex
	var transientLogLines int
	logger := funcr.New(func(prefix, args string) {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(args, "transient error listing deployments") {
			transientLogLines++
		}
	}, funcr.Options{})
	ctx := logr.NewContext(context.Background(), logger)

	err := WaitForRollout(ctx, NewKubeClientFromInterface(fakeClient), "app-ns", 400*time.Millisecond, 30*time.Millisecond)
	require.Error(t, err)
	require.GreaterOrEqual(t, listCalls, 3, "test setup requires at least three polls")

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 2, transientLogLines,
		"an identical transient error recurring after a clean poll should be logged again, not suppressed by stale dedup state")
}

func TestCreateRevisionConfigMap(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	kubeClient := NewKubeClientFromInterface(fakeClient)

	err := CreateRevisionConfigMap(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)

	cm, err := fakeClient.CoreV1().ConfigMaps("aks-istio-system").Get(context.Background(), "istio-shared-configmap-asm-1-29", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "asm-1-29", cm.Labels["istio.io/rev"])
	assert.Contains(t, cm.Data["mesh"], "ext-authz")

	err = CreateRevisionConfigMap(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)
}

func TestCreateRevisionConfigMap_UpdateDoesNotMutateFetchedObject(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "istio-shared-configmap-asm-1-29",
			Namespace: "aks-istio-system",
			Labels: map[string]string{
				"istio.io/rev":                 "asm-1-29",
				"app.kubernetes.io/managed-by": "Helm",
				"helm.sh/chart":                "istio-config-0.1.0",
			},
		},
		Data: map[string]string{"mesh": "old-data"},
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	err := CreateRevisionConfigMap(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)

	cm, err := fakeClient.CoreV1().ConfigMaps("aks-istio-system").Get(context.Background(), "istio-shared-configmap-asm-1-29", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "asm-1-29", cm.Labels["istio.io/rev"])
	assert.Equal(t, "Helm", cm.Labels["app.kubernetes.io/managed-by"], "should preserve existing labels")
	assert.Equal(t, "istio-config-0.1.0", cm.Labels["helm.sh/chart"], "should preserve existing labels")
	assert.Contains(t, cm.Data["mesh"], "ext-authz")
}

func TestCreateRevisionConfigMap_UpdatePreservesAnnotations(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "istio-shared-configmap-asm-1-29",
			Namespace: "aks-istio-system",
			Labels:    map[string]string{"istio.io/rev": "asm-1-29"},
			Annotations: map[string]string{
				"kubectl.kubernetes.io/last-applied-configuration": "{}",
				"custom-annotation": "keep-me",
			},
		},
		Data: map[string]string{"mesh": "old-data"},
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	err := CreateRevisionConfigMap(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)

	cm, err := fakeClient.CoreV1().ConfigMaps("aks-istio-system").Get(context.Background(), "istio-shared-configmap-asm-1-29", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "{}", cm.Annotations["kubectl.kubernetes.io/last-applied-configuration"], "should preserve existing annotations")
	assert.Equal(t, "keep-me", cm.Annotations["custom-annotation"], "should preserve existing annotations")
}

func TestDeleteRevisionConfigMap(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "istio-shared-configmap-asm-1-28",
			Namespace: "aks-istio-system",
			Labels:    map[string]string{"istio.io/rev": "asm-1-28"},
		},
		Data: map[string]string{"mesh": "test"},
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	err := DeleteRevisionConfigMap(context.Background(), kubeClient, "asm-1-28")
	require.NoError(t, err)

	_, err = fakeClient.CoreV1().ConfigMaps("aks-istio-system").Get(context.Background(), "istio-shared-configmap-asm-1-28", metav1.GetOptions{})
	assert.True(t, apierrors.IsNotFound(err), "ConfigMap should be deleted")
}

func TestDeleteRevisionConfigMap_NotFoundIsNoop(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset())

	err := DeleteRevisionConfigMap(context.Background(), kubeClient, "asm-1-28")
	require.NoError(t, err, "deleting a non-existent ConfigMap should not error")
}

func TestWaitForRolloutAllNamespaces_ConcurrentSuccess(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-b", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-c", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ns-a", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](2)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 2, ReadyReplicas: 2},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "ns-b", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](3)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 3, ReadyReplicas: 3},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "gate", Namespace: "ns-c", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	))

	err := WaitForRolloutAllNamespaces(context.Background(), kubeClient, 5*time.Second, 100*time.Millisecond)
	require.NoError(t, err)
}

func TestWaitForRolloutAllNamespaces_ConcurrentErrors(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-ok", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-slow", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		// ns-ok: ready
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ns-ok", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
		// ns-slow: stuck --will timeout
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck", Namespace: "ns-slow", Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	))

	err := WaitForRolloutAllNamespaces(context.Background(), kubeClient, 200*time.Millisecond, 50*time.Millisecond)
	assert.Error(t, err)
	assert.ErrorContains(t, err, "ns-slow")
}

func TestWaitForRolloutAllNamespaces_ContextCancellation(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "stuck", Namespace: "ns-a", Generation: 2},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 0, ReadyReplicas: 0},
		},
	))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := WaitForRolloutAllNamespaces(ctx, kubeClient, 5*time.Second, 50*time.Millisecond)
	assert.Error(t, err, "should fail promptly when context is already cancelled")
}

func TestWaitForRolloutAllNamespaces_ParentContextDeadlineIsNotTransient(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		// Block like a real in-flight request, then fail with the shape client-go
		// returns when the caller's context expires mid-request.
		<-ctx.Done()
		return true, nil, &url.Error{Op: "Get", URL: "https://apiserver/api/v1/namespaces", Err: ctx.Err()}
	})

	err := WaitForRolloutAllNamespaces(ctx, NewKubeClientFromInterface(fakeClient), 5*time.Second, 20*time.Millisecond)
	require.Error(t, err)
	assert.ErrorContains(t, err, "failed to get mesh namespaces: failed to list mesh namespaces: Get",
		"expiry of the parent upgrade context must abort with the raw error, not be retried as a transient namespace-list error")
	assert.NotContains(t, err.Error(), "last error:",
		"the parent-context expiry must not be reported as a transient error that was being retried")
}

func TestWaitForRolloutAllNamespaces_RetriesTransientNamespaceListError(t *testing.T) {
	shortNamespaceListPollInterval(t)
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "ns-a", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, ReadyReplicas: 1},
		},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError(
				"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
		}
		return false, nil, nil
	})

	err := WaitForRolloutAllNamespaces(context.Background(), NewKubeClientFromInterface(fakeClient), 5*time.Second, 50*time.Millisecond)
	require.NoError(t, err, "apiserver namespace list timeout should be retried within the namespace-list retry budget")
	assert.GreaterOrEqual(t, listCalls, 2, "expected a retry after the transient timeout")
}

// shortNamespaceListPollInterval keeps retry tests fast; restored via t.Cleanup.
func shortNamespaceListPollInterval(t *testing.T) {
	t.Helper()
	original := namespaceListPollInterval
	namespaceListPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { namespaceListPollInterval = original })
}

func TestUpdateMeshNamespaceLabels_RetriesTransientNamespaceListError(t *testing.T) {
	shortNamespaceListPollInterval(t)
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError(
				"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
		}
		return false, nil, nil
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	updated, err := UpdateMeshNamespaceLabels(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err, "a transient apiserver error on the namespace list should be retried, not fail the label update")
	assert.Equal(t, 1, updated)
	assert.GreaterOrEqual(t, listCalls, 2, "expected a retry after the transient timeout")
}

func TestExecuteRestartAllNamespaces_RetriesTransientNamespaceListError(t *testing.T) {
	shortNamespaceListPollInterval(t)
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
	)
	listCalls := 0
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError(
				"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
		}
		return false, nil, nil
	})
	kubeClient := NewKubeClientFromInterface(fakeClient)

	_, err := ExecuteRestartAllNamespaces(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err, "a transient apiserver error on the namespace list should be retried, not fail the restart")
	assert.GreaterOrEqual(t, listCalls, 2, "expected a retry after the transient timeout")
}

func TestExecuteRestartAllNamespaces_PermanentNamespaceListErrorNotRewrapped(t *testing.T) {
	fakeClient := fake.NewSimpleClientset()
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("namespace list forbidden")
	})

	_, err := ExecuteRestartAllNamespaces(context.Background(), NewKubeClientFromInterface(fakeClient), "asm-1-29")
	assert.EqualError(t, err, "failed to list mesh namespaces for restart: failed to list mesh namespaces: namespace list forbidden",
		"the retry helper must not add its own layer to a permanent error")
}

func TestGetMeshNamespacesWithRetry_PermanentErrorAfterTransientIsNotBlamedOnRetry(t *testing.T) {
	shortNamespaceListPollInterval(t)
	fakeClient := fake.NewSimpleClientset()
	listCalls := 0
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
		}
		return true, nil, fmt.Errorf("namespace list forbidden")
	})

	_, err := getMeshNamespacesWithRetry(context.Background(), NewKubeClientFromInterface(fakeClient))
	assert.EqualError(t, err, "failed to list mesh namespaces: namespace list forbidden")
}

func TestGetMeshNamespacesWithRetry_CallerTimeoutIsNotBlamedOnApiserver(t *testing.T) {
	shortNamespaceListPollInterval(t)
	fakeClient := fake.NewSimpleClientset()
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
	})
	// The caller's deadline (e.g. the overall upgrade timeout) expires between polls,
	// long before the namespace-list budget.
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()

	_, err := getMeshNamespacesWithRetry(ctx, NewKubeClientFromInterface(fakeClient))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), "last error", "the caller's own timeout must not be blamed on the apiserver")
}

func TestGetMeshNamespacesWithRetry_PermanentErrorAtBudgetDeadlineIsReturned(t *testing.T) {
	shortNamespaceListPollInterval(t)
	original := namespaceListRetryTimeout
	namespaceListRetryTimeout = 100 * time.Millisecond
	t.Cleanup(func() { namespaceListRetryTimeout = original })
	fakeClient := fake.NewSimpleClientset()
	listCalls := 0
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		listCalls++
		if listCalls == 1 {
			return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
		}
		time.Sleep(120 * time.Millisecond) // outlives the budget deadline
		return true, nil, fmt.Errorf("namespace list forbidden")
	})

	_, err := getMeshNamespacesWithRetry(context.Background(), NewKubeClientFromInterface(fakeClient))
	assert.EqualError(t, err, "failed to list mesh namespaces: namespace list forbidden")
}

func TestGetMeshNamespacesWithRetry_PersistentTransientErrorReportsLastError(t *testing.T) {
	shortNamespaceListPollInterval(t)
	original := namespaceListRetryTimeout
	namespaceListRetryTimeout = 100 * time.Millisecond
	t.Cleanup(func() { namespaceListRetryTimeout = original })
	fakeClient := fake.NewSimpleClientset()
	start := time.Now()
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		// Like a real request: take time, so the final attempt outlives the budget, and
		// fail that attempt the way client-go does when its context expires.
		time.Sleep(30 * time.Millisecond)
		if time.Since(start) > namespaceListRetryTimeout+5*time.Millisecond {
			return true, nil, &url.Error{Op: "Get", URL: "https://apiserver/api/v1/namespaces", Err: context.DeadlineExceeded}
		}
		return true, nil, apierrors.NewTimeoutError("the server was unable to return a response in the time allotted", 0)
	})

	_, err := getMeshNamespacesWithRetry(context.Background(), NewKubeClientFromInterface(fakeClient))
	require.Error(t, err)
	assert.ErrorContains(t, err, "gave up retrying mesh namespace list")
	assert.ErrorContains(t, err, "last error: failed to list mesh namespaces: Timeout: the server was unable to return a response")
}

func TestWaitForRolloutAllNamespaces_NamespaceListRetryBudgetIsIndependentOfRolloutTimeout(t *testing.T) {
	original := namespaceListRetryTimeout
	namespaceListRetryTimeout = 150 * time.Millisecond
	t.Cleanup(func() { namespaceListRetryTimeout = original })

	fakeClient := fake.NewSimpleClientset()
	fakeClient.PrependReactor("list", "namespaces", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewTimeoutError(
			"the server was unable to return a response in the time allotted, but may still be processing the request", 0)
	})

	start := time.Now()
	err := WaitForRolloutAllNamespaces(context.Background(), NewKubeClientFromInterface(fakeClient), 5*time.Second, 50*time.Millisecond)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Less(t, elapsed, 1*time.Second,
		"a persistent transient namespace-list error should give up on its own short budget, not consume the much longer RolloutTimeout")
}

func TestExecuteRestartAllNamespaces_ConcurrentSuccess(t *testing.T) {
	kubeClient := NewKubeClientFromInterface(fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-b", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		// ns-a: stale pod
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pod-a", Namespace: "ns-a",
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
				OwnerReferences: []metav1.OwnerReference{{Name: "rs-a", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "rs-a", Namespace: "ns-a",
				OwnerReferences: []metav1.OwnerReference{{Name: "deploy-a", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "deploy-a", Namespace: "ns-a"}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}},
		// ns-b: stale pod
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "pod-b", Namespace: "ns-b",
				Annotations:     map[string]string{"sidecar.istio.io/status": `{"revision":"asm-1-28"}`},
				OwnerReferences: []metav1.OwnerReference{{Name: "rs-b", Kind: "ReplicaSet", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		},
		&appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "rs-b", Namespace: "ns-b",
				OwnerReferences: []metav1.OwnerReference{{Name: "deploy-b", Kind: "Deployment", APIVersion: "apps/v1", Controller: ptr.To(true)}},
			},
		},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "deploy-b", Namespace: "ns-b"}, Spec: appsv1.DeploymentSpec{Replicas: ptr.To[int32](1)}},
	))

	results, err := ExecuteRestartAllNamespaces(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)
	require.Len(t, results, 2)

	restartedByNS := map[string][]string{}
	for _, r := range results {
		restartedByNS[r.Namespace] = r.Restarted
	}
	assert.Contains(t, restartedByNS["ns-a"], "deployment/deploy-a")
	assert.Contains(t, restartedByNS["ns-b"], "deployment/deploy-b")
}

func TestUpdateMeshNamespaceLabels(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "app-ns", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other-ns", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "already-correct", Labels: map[string]string{"istio.io/rev": "asm-1-29"}}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "no-mesh"}},
	)
	kubeClient := NewKubeClientFromInterface(fakeClient)

	updated, err := UpdateMeshNamespaceLabels(context.Background(), kubeClient, "asm-1-29")
	require.NoError(t, err)
	assert.Equal(t, 2, updated)

	ns1, err := fakeClient.CoreV1().Namespaces().Get(context.Background(), "app-ns", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "asm-1-29", ns1.Labels["istio.io/rev"])

	ns2, err := fakeClient.CoreV1().Namespaces().Get(context.Background(), "other-ns", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, "asm-1-29", ns2.Labels["istio.io/rev"])

	ns3, err := fakeClient.CoreV1().Namespaces().Get(context.Background(), "no-mesh", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Empty(t, ns3.Labels["istio.io/rev"])
}

func TestNamespaceCacheInvalidation(t *testing.T) {
	fakeClient := fake.NewSimpleClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a", Labels: map[string]string{"istio.io/rev": "asm-1-28"}}},
	)
	kubeClient := NewKubeClientFromInterface(fakeClient)

	ns1, err := kubeClient.GetMeshNamespaces(context.Background())
	require.NoError(t, err)
	assert.Len(t, ns1, 1)

	_, err = fakeClient.CoreV1().Namespaces().Create(context.Background(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "ns-b", Labels: map[string]string{"istio.io/rev": "asm-1-29"}},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	stale, err := kubeClient.GetMeshNamespaces(context.Background())
	require.NoError(t, err)
	assert.Len(t, stale, 1, "cached result should be stale")

	kubeClient.InvalidateNamespaceCache()

	fresh, err := kubeClient.GetMeshNamespaces(context.Background())
	require.NoError(t, err)
	assert.Len(t, fresh, 2, "after invalidation should see new namespace")
}

func TestParseSidecarRevisionFromImage(t *testing.T) {
	tests := []struct {
		name    string
		pod     corev1.Pod
		wantRev string
		wantOK  bool
	}{
		{
			name: "valid asm image tag",
			pod: corev1.Pod{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "istio-proxy", Image: "mcr.microsoft.com/oss/istio/proxyv2:asm-1-29-3"},
				}},
			},
			wantRev: "asm-1-29",
			wantOK:  true,
		},
		{
			name: "no istio-proxy container",
			pod: corev1.Pod{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "app", Image: "myapp:latest"},
				}},
			},
			wantOK: false,
		},
		{
			name: "image without tag",
			pod: corev1.Pod{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "istio-proxy", Image: "mcr.microsoft.com/oss/istio/proxyv2"},
				}},
			},
			wantOK: false,
		},
		{
			name: "image with non-asm tag",
			pod: corev1.Pod{
				Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "istio-proxy", Image: "mcr.microsoft.com/oss/istio/proxyv2:1.29.0"},
				}},
			},
			wantOK: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rev, ok := parseSidecarRevisionFromImage(tt.pod)
			assert.Equal(t, tt.wantOK, ok)
			if tt.wantOK {
				assert.Equal(t, tt.wantRev, rev)
			}
		})
	}
}

func TestParseSidecarRevision_FallsBackToImage(t *testing.T) {
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: map[string]string{"sidecar.istio.io/status": "invalid-json"},
		},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "istio-proxy", Image: "mcr.microsoft.com/oss/istio/proxyv2:asm-1-29-3"},
		}},
	}
	rev, ok := parseSidecarRevision(pod)
	assert.True(t, ok)
	assert.Equal(t, "asm-1-29", rev)
}

func TestMatchesSelector(t *testing.T) {
	tests := []struct {
		name     string
		labels   map[string]string
		selector map[string]string
		want     bool
	}{
		{
			name:     "nil selector matches nothing",
			labels:   map[string]string{"app": "gw"},
			selector: nil,
			want:     false,
		},
		{
			name:     "empty selector matches nothing",
			labels:   map[string]string{"app": "gw"},
			selector: map[string]string{},
			want:     false,
		},
		{
			name:     "matching selector",
			labels:   map[string]string{"app": "gw", "env": "prod"},
			selector: map[string]string{"app": "gw"},
			want:     true,
		},
		{
			name:     "non-matching selector",
			labels:   map[string]string{"app": "web"},
			selector: map[string]string{"app": "gw"},
			want:     false,
		},
		{
			name:     "nil labels with selector",
			labels:   nil,
			selector: map[string]string{"app": "gw"},
			want:     false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, matchesSelector(tc.labels, tc.selector), "test case: %s", tc.name)
		})
	}
}

func TestCheckWorkloadPending(t *testing.T) {
	tests := []struct {
		name               string
		kind, workloadName string
		desired, updated   int32
		ready              int32
		gen, observed      int64
		want               string
	}{
		{
			name: "zero desired is not pending",
			kind: "Deployment", workloadName: "app",
			desired: 0, updated: 0, ready: 0, gen: 1, observed: 1,
			want: "",
		},
		{
			name: "generation lag",
			kind: "Deployment", workloadName: "app",
			desired: 2, updated: 2, ready: 2, gen: 3, observed: 2,
			want: "Deployment/app(generation-lag)",
		},
		{
			name: "partial ready",
			kind: "StatefulSet", workloadName: "db",
			desired: 3, updated: 3, ready: 1, gen: 1, observed: 1,
			want: "StatefulSet/db(1/3)",
		},
		{
			name: "fully ready",
			kind: "DaemonSet", workloadName: "agent",
			desired: 5, updated: 5, ready: 5, gen: 2, observed: 2,
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := checkWorkloadPending(tt.kind, tt.workloadName, tt.desired, tt.updated, tt.ready, tt.gen, tt.observed)
			assert.Equal(t, tt.want, got)
		})
	}
}
