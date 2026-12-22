// Copyright 2023 Clastix Labs
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2" //nolint:revive
	. "github.com/onsi/gomega"    //nolint:revive
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/event"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

var _ = Describe("KamajiControlPlane controller setup", func() {
	// setup runs SetupWithManager against an API server that answers every request with the given status code.
	setup := func(ctx SpecContext, statusCode int) error {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(statusCode)
		}))
		DeferCleanup(server.Close)

		mgr, err := ctrl.NewManager(&rest.Config{Host: server.URL}, ctrl.Options{
			Scheme:     scheme.Scheme,
			Metrics:    metricsserver.Options{BindAddress: "0"},
			Controller: config.Controller{SkipNameValidation: ptr.To(true)},
		})
		Expect(err).NotTo(HaveOccurred())

		return (&KamajiControlPlaneReconciler{}).SetupWithManager(ctx, mgr, make(chan event.GenericEvent))
	}

	It("succeeds when the TenantControlPlane CRD is not installed", func(ctx SpecContext) {
		Expect(setup(ctx, http.StatusNotFound)).To(Succeed())
	})

	DescribeTable("fails when the discovery of the TenantControlPlane CRD fails", func(ctx SpecContext, statusCode int) {
		Expect(setup(ctx, statusCode)).To(MatchError(ErrTenantControlPlaneDiscovery))
	},
		Entry("with a forbidden error", http.StatusForbidden),
		Entry("with an internal error", http.StatusInternalServerError),
		Entry("with an unavailable API server", http.StatusServiceUnavailable),
	)
})
