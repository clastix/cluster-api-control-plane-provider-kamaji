// Copyright 2023 Clastix Labs
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"time"

	kamajiv1alpha1 "github.com/clastix/kamaji/api/v1alpha1"
	. "github.com/onsi/ginkgo/v2" //nolint:revive
	. "github.com/onsi/gomega"    //nolint:revive
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/clastix/cluster-api-control-plane-provider-kamaji/api/v1alpha2"
	"github.com/clastix/cluster-api-control-plane-provider-kamaji/pkg/externalclusterreference"
	"github.com/clastix/cluster-api-control-plane-provider-kamaji/pkg/indexers"
)

var _ = Describe("Secrets caching", func() {
	const (
		namespace     = "default"
		kubeconfigKey = "kubeconfig"
	)

	var (
		ctx context.Context
		mgr ctrl.Manager
	)

	create := func(obj client.Object) {
		GinkgoHelper()
		Expect(k8sClient.Create(ctx, obj)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(context.Background(), obj))).To(Succeed())
		})
	}

	createSecret := func(name string, secretType corev1.SecretType, data map[string][]byte) *corev1.Secret {
		GinkgoHelper()

		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}, Type: secretType, Data: data}
		create(secret)

		return secret
	}

	BeforeEach(func() {
		var cancel context.CancelFunc

		ctx, cancel = context.WithCancel(context.Background()) //nolint:fatcontext
		DeferCleanup(cancel)

		scheme := runtime.NewScheme()
		utilruntime.Must(clientgoscheme.AddToScheme(scheme))
		utilruntime.Must(kamajiv1alpha1.AddToScheme(scheme))
		utilruntime.Must(v1alpha2.AddToScheme(scheme))

		var err error

		mgr, err = ctrl.NewManager(cfg, ctrl.Options{
			Scheme:  scheme,
			Metrics: server.Options{BindAddress: "0"},
			Cache:   ManagerCacheOptions(),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(indexers.SetupWithManager(ctx, mgr)).To(Succeed())

		go func() {
			defer GinkgoRecover()

			Expect(mgr.Start(ctx)).To(Succeed())
		}()

		Expect(mgr.GetCache().WaitForCacheSync(ctx)).To(BeTrue())
	})

	It("leaves the Helm releases out of the management cluster cache", func() {
		before := createSecret("sh.helm.release.v1.before.v1", helmReleaseSecretType, map[string][]byte{"release": []byte("x")})

		Expect(mgr.GetClient().List(ctx, &corev1.SecretList{})).To(Succeed(), "the informer must be running before creating the next ones")

		after := createSecret("sh.helm.release.v1.after.v1", helmReleaseSecretType, map[string][]byte{"release": []byte("x")})
		kubeconfig := createSecret("cache-kubeconfig", corev1.SecretTypeOpaque, map[string][]byte{kubeconfigKey: []byte("x")})

		// Created last: once indexed, the previous events have been processed too.
		Eventually(func(g Gomega) {
			var list corev1.SecretList

			key := namespace + "/" + kubeconfig.Name + "/" + kubeconfigKey
			g.Expect(mgr.GetClient().List(ctx, &list, client.MatchingFields{indexers.ExternalClusterReferenceSecretField: key})).To(Succeed())
			g.Expect(list.Items).To(HaveLen(1))
		}).WithTimeout(10 * time.Second).Should(Succeed())

		for _, secret := range []*corev1.Secret{before, after} {
			err := mgr.GetClient().Get(ctx, client.ObjectKeyFromObject(secret), &corev1.Secret{})
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "%s must not be cached, got: %v", secret.Name, err)
		}
	})

	Context("with an ExternalClusterReference", func() {
		var (
			reconciler *ExternalClusterReferenceReconciler
			secret     *corev1.Secret
			storeKey   string
		)

		// newKubeconfig returns the kubeconfig of a new user which can get Secrets, but neither list nor watch them.
		newKubeconfig := func(user string) []byte {
			GinkgoHelper()

			role := &rbacv1.ClusterRole{
				ObjectMeta: metav1.ObjectMeta{Name: user},
				Rules: []rbacv1.PolicyRule{
					{APIGroups: []string{""}, Resources: []string{"secrets"}, Verbs: []string{"get"}},
					{APIGroups: []string{kamajiv1alpha1.GroupVersion.Group}, Resources: []string{"tenantcontrolplanes"}, Verbs: []string{"*"}},
				},
			}
			create(role)
			create(&rbacv1.ClusterRoleBinding{
				ObjectMeta: metav1.ObjectMeta{Name: user},
				RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
				Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.UserKind, Name: user}},
			})

			authUser, err := testEnv.AddUser(envtest.User{Name: user}, nil)
			Expect(err).NotTo(HaveOccurred())

			kubeconfig, err := authUser.KubeConfig()
			Expect(err).NotTo(HaveOccurred())

			return kubeconfig
		}

		// remoteManager reconciles the Secret until the manager for its current revision is stored.
		remoteManager := func() ctrl.Manager {
			GinkgoHelper()

			var remote ctrl.Manager

			Eventually(func(g Gomega) { //nolint:varnamelen
				_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(secret)})
				g.Expect(err).NotTo(HaveOccurred())

				var found bool

				remote, found = reconciler.Store.Get(storeKey, secret.ResourceVersion)
				g.Expect(found).To(BeTrue())
			}).WithTimeout(10 * time.Second).Should(Succeed())

			return remote
		}

		readSecret := func(remote ctrl.Manager, key client.ObjectKey) (*corev1.Secret, error) {
			getCtx, getCancel := context.WithTimeout(ctx, 5*time.Second)
			defer getCancel()

			var out corev1.Secret

			err := remote.GetClient().Get(getCtx, key, &out)

			return &out, err //nolint:wrapcheck
		}

		BeforeEach(func() {
			reconciler = &ExternalClusterReferenceReconciler{
				Client:         mgr.GetClient(),
				Store:          externalclusterreference.NewStore(),
				TriggerChannel: make(chan event.GenericEvent),
			}

			secret = createSecret("external-cluster", corev1.SecretTypeOpaque, map[string][]byte{kubeconfigKey: newKubeconfig("ecr-first")})
			storeKey = namespace + "/" + secret.Name + "/" + kubeconfigKey

			create(&v1alpha2.KamajiControlPlane{
				ObjectMeta: metav1.ObjectMeta{Name: "external", Namespace: namespace},
				Spec: v1alpha2.KamajiControlPlaneSpec{
					KamajiControlPlaneFields: v1alpha2.KamajiControlPlaneFields{
						Deployment: v1alpha2.DeploymentComponent{
							ExternalClusterReference: &v1alpha2.ExternalClusterReference{
								KubeconfigSecretName: secret.Name,
								KubeconfigSecretKey:  kubeconfigKey,
								DeploymentNamespace:  namespace,
							},
						},
					},
					Version: "1.31.0",
				},
			})
		})

		It("reads the external cluster Secrets live, with no permission to list them", func() {
			source := createSecret("tcp-ca", corev1.SecretTypeOpaque, map[string][]byte{"ca.crt": []byte("one")})
			remote := remoteManager()

			got, err := readSecret(remote, client.ObjectKeyFromObject(source))
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Data).To(HaveKeyWithValue("ca.crt", []byte("one")))

			source.Data["ca.crt"] = []byte("two")
			Expect(k8sClient.Update(ctx, source)).To(Succeed())

			got, err = readSecret(remote, client.ObjectKeyFromObject(source))
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Data).To(HaveKeyWithValue("ca.crt", []byte("two")))
		})

		It("does not rate limit the external cluster client", func() {
			Expect(remoteManager().GetConfig().QPS).To(BeNumerically("<", 0))
		})

		It("replaces the manager when the kubeconfig is rotated", func() {
			source := createSecret("tcp-rotation", corev1.SecretTypeOpaque, map[string][]byte{"ca.crt": []byte("one")})
			previous := remoteManager()

			secret.Data[kubeconfigKey] = newKubeconfig("ecr-second")
			Expect(k8sClient.Update(ctx, secret)).To(Succeed())

			// The previous credentials are revoked: only the new ones can read the Secret.
			Expect(k8sClient.Delete(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "ecr-first"}})).To(Succeed())

			current := remoteManager()
			Expect(current).NotTo(BeIdenticalTo(previous))

			_, err := readSecret(current, client.ObjectKeyFromObject(source))
			Expect(err).NotTo(HaveOccurred())

			Eventually(func() bool {
				_, err := readSecret(previous, client.ObjectKeyFromObject(source))

				return apierrors.IsForbidden(err)
			}).WithTimeout(10 * time.Second).Should(BeTrue())
		})
	})
})
