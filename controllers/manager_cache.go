// Copyright 2023 Clastix Labs
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/fields"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// helmReleaseSecretType is the type of the Secrets where Helm stores the release revisions.
const helmReleaseSecretType = "helm.sh/release.v1" //nolint:gosec

// ManagerCacheOptions returns the cache options for the management cluster.
//
// The controllers watch Secrets cluster-wide, and the kubeconfig ones referenced by an ExternalClusterReference
// are user-provided, with no label to select them. The Helm releases are never used here, although they usually
// account for most of the Secrets data in a management cluster: leaving them out reduces the memory footprint.
func ManagerCacheOptions() cache.Options {
	return cache.Options{
		ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: {
				Field: fields.OneTermNotEqualSelector("type", helmReleaseSecretType),
			},
		},
	}
}
