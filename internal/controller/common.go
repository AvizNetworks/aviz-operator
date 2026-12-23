/*
Copyright 2026 Aviz Networks.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// finalizerName blocks deletion until the ONES object is cleaned up.
	finalizerName = "ones.aviznetworks.com/finalizer"

	// adoptAnnotation, set to "true", lets a Tenant or VPCPeering take over an
	// object that already exists in ONES. Without it the operator refuses, so
	// that deleting the Kubernetes object cannot delete something it never
	// created.
	adoptAnnotation = "ones.aviznetworks.com/adopt"

	// createRequestedAnnotation is set just before the operator asks ONES to
	// create the object, so that if the call times out after ONES created it,
	// the next reconcile knows the object is ours rather than pre-existing.
	createRequestedAnnotation = "ones.aviznetworks.com/create-requested"

	// annotationTrue is the value that turns on a boolean annotation.
	annotationTrue = "true"

	conditionReady = "Ready"

	// tenantRefIndex indexes GPUAllocations and ServerAllocations by
	// spec.tenantRef.
	tenantRefIndex = ".spec.tenantRef"
)

// Condition reasons.
const (
	reasonReady               = "Ready"
	reasonCreating            = "Creating"
	reasonConfiguring         = "Configuring"
	reasonConfigurationFailed = "ConfigurationFailed"
	reasonAlreadyExists       = "AlreadyExists"
	reasonInvalidSpec         = "InvalidSpec"
	reasonONESError           = "ONESError"
	reasonDeleting            = "Deleting"
	reasonTenantNotFound      = "TenantNotFound"
	reasonTenantNotReady      = "TenantNotReady"
	reasonApplying            = "Applying"
	reasonServerConflict      = "ServerConflict"
	reasonDrifted             = "Drifted"
)

// DefaultResyncInterval is how often a Ready object is checked against ONES
// unless ONES_RESYNC_INTERVAL says otherwise.
const DefaultResyncInterval = 5 * time.Minute

// Requeue intervals. Variables so tests can shorten them.
var (
	pollInterval   = 15 * time.Second      // waiting on ONES or a dependency
	errorInterval  = 30 * time.Second      // after a ONES error
	resyncInterval = DefaultResyncInterval // drift check once Ready
)

// SetResyncInterval sets how often a Ready object is checked against ONES.
// Call it before the manager starts.
func SetResyncInterval(d time.Duration) { resyncInterval = d }

func setReady(conds *[]metav1.Condition, generation int64, ok bool, reason, msg string) {
	status := metav1.ConditionFalse
	if ok {
		status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(conds, metav1.Condition{
		Type:               conditionReady,
		Status:             status,
		Reason:             reason,
		Message:            msg,
		ObservedGeneration: generation,
	})
}

func isTrue(conds []metav1.Condition, t string) bool {
	return meta.IsStatusConditionTrue(conds, t)
}
