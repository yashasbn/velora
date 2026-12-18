/*
Copyright 2026 Velora Authors.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU General Public License for more details.

You should have received a copy of the GNU General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package controllers_test

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vv1 "github.com/yashasbn/velora/api/v1alpha1"
	fakeairflow "github.com/yashasbn/velora/internal/airflow"
)

// Timeout and polling interval for Eventually/Consistently blocks.
const (
	timeout  = 30 * time.Second
	interval = 250 * time.Millisecond
)

var _ = Describe("DataPipeline Controller", func() {
	ctx := context.Background()

	// Helper: create a minimal DataPipeline for each test.
	newPipeline := func(name, bucket, secretRef string) *vv1.DataPipeline {
		return &vv1.DataPipeline{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: "default",
			},
			Spec: vv1.DataPipelineSpec{
				Schedule: "0 2 * * *",
				Image: vv1.ImageSpec{
					Repository: "apache/airflow",
					Tag:        "2.9.3",
				},
				Source: vv1.SourceSpec{
					Type:      "postgres",
					SecretRef: secretRef,
				},
				Destination: vv1.DestinationSpec{
					Type:   "minio",
					Bucket: bucket,
				},
				Transform:    "sql",
				TransformRef: "transforms/daily-sales.sql",
				Retries:      3,
				Timeout:      "30m",
			},
		}
	}

	// Helper: create a Secret so secret validation passes.
	createSecret := func(name, namespace string) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
			},
			Data: map[string][]byte{
				"host":     []byte("postgres.default.svc.cluster.local"),
				"port":     []byte("5432"),
				"username": []byte("airflow"),
				"password": []byte("secret"),
				"database": []byte("sales"),
			},
		}
		Expect(k8sClient.Create(ctx, secret)).Should(Succeed())
	}

	// -------------------------------------------------------------------------
	Describe("Creating a DataPipeline", func() {
		It("should add the finalizer on creation", func() {
			dp := newPipeline("test-finalizer-added", "test-bucket-finalizer", "test-secret-1")
			createSecret("test-secret-1", "default")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() bool {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				for _, f := range updated.Finalizers {
					if f == vv1.FinalizerName {
						return true
					}
				}
				return false
			}, timeout, interval).Should(BeTrue(), "finalizer should be added")
		})

		It("should provision the MinIO bucket (BucketCreated condition = True)", func() {
			createSecret("test-secret-bucket", "default")
			dp := newPipeline("test-bucket-created", "test-bucket-for-pipeline", "test-secret-bucket")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() bool {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				cond := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionBucketCreated)
				return cond != nil && cond.Status == metav1.ConditionTrue
			}, timeout, interval).Should(BeTrue(), "BucketCreated condition should be True")

			// Verify the bucket was actually created in the fake client.
			Expect(fakeMinioClient.Buckets["test-bucket-for-pipeline"]).To(BeTrue())
		})

		It("should create a ConfigMap with pipeline configuration", func() {
			createSecret("test-secret-cm", "default")
			dp := newPipeline("test-configmap", "test-bucket-cm", "test-secret-cm")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() bool {
				cm := &corev1.ConfigMap{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      "test-configmap-pipeline-config",
					Namespace: "default",
				}, cm)
				return err == nil
			}, timeout, interval).Should(BeTrue(), "ConfigMap should be created")

			cm := &corev1.ConfigMap{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "test-configmap-pipeline-config",
				Namespace: "default",
			}, cm)).Should(Succeed())

			Expect(cm.Data["pipeline.name"]).To(Equal("test-configmap"))
			Expect(cm.Data["pipeline.schedule"]).To(Equal("0 2 * * *"))
			Expect(cm.Data["pipeline.dest.bucket"]).To(Equal("test-bucket-cm"))
		})

		It("should create a CronJob with the correct schedule", func() {
			createSecret("test-secret-cron", "default")
			dp := newPipeline("test-cronjob", "test-bucket-cron", "test-secret-cron")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() bool {
				cj := &batchv1.CronJob{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      "test-cronjob-pipeline-cron",
					Namespace: "default",
				}, cj)
				return err == nil
			}, timeout, interval).Should(BeTrue(), "CronJob should be created")

			cj := &batchv1.CronJob{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name:      "test-cronjob-pipeline-cron",
				Namespace: "default",
			}, cj)).Should(Succeed())

			Expect(cj.Spec.Schedule).To(Equal("0 2 * * *"))
		})

		It("should reach Ready phase when all resources reconcile", func() {
			createSecret("test-secret-ready", "default")
			dp := newPipeline("test-ready-phase", "test-bucket-ready", "test-secret-ready")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() string {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				return updated.Status.Phase
			}, timeout, interval).Should(Equal(vv1.PhaseReady))
		})

		It("should set Ready condition to True when all sub-resources are reconciled", func() {
			createSecret("test-secret-cond", "default")
			dp := newPipeline("test-ready-condition", "test-bucket-cond", "test-secret-cond")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() bool {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				cond := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionReady)
				return cond != nil && cond.Status == metav1.ConditionTrue
			}, timeout, interval).Should(BeTrue(), "Ready condition should be True")
		})
	})

	// -------------------------------------------------------------------------
	Describe("Updating a DataPipeline", func() {
		It("should update the CronJob when the schedule changes", func() {
			createSecret("test-secret-update", "default")
			dp := newPipeline("test-schedule-update", "test-bucket-update", "test-secret-update")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			// Wait for initial CronJob to be created.
			Eventually(func() bool {
				cj := &batchv1.CronJob{}
				return k8sClient.Get(ctx, types.NamespacedName{
					Name: "test-schedule-update-pipeline-cron", Namespace: "default",
				}, cj) == nil
			}, timeout, interval).Should(BeTrue())

			// Update the schedule.
			updated := &vv1.DataPipeline{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)).Should(Succeed())
			updated.Spec.Schedule = "30 3 * * *"
			Expect(k8sClient.Update(ctx, updated)).Should(Succeed())

			// Verify CronJob schedule is updated.
			Eventually(func() string {
				cj := &batchv1.CronJob{}
				_ = k8sClient.Get(ctx, types.NamespacedName{
					Name: "test-schedule-update-pipeline-cron", Namespace: "default",
				}, cj)
				return cj.Spec.Schedule
			}, timeout, interval).Should(Equal("30 3 * * *"))
		})

		It("should update retry and resource settings without a schedule change", func() {
			createSecret("test-secret-job-settings", "default")
			dp := newPipeline("test-job-settings", "test-bucket-job-settings", "test-secret-job-settings")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			cronKey := types.NamespacedName{Name: dp.Name + "-pipeline-cron", Namespace: dp.Namespace}
			cj := &batchv1.CronJob{}
			Eventually(func() error {
				return k8sClient.Get(ctx, cronKey, cj)
			}, timeout, interval).Should(Succeed())
			suspend := true
			automount := false
			cj.Spec.Suspend = &suspend
			cj.Spec.JobTemplate.Spec.Template.Spec.AutomountServiceAccountToken = &automount
			cj.Spec.JobTemplate.Spec.Template.Labels["team"] = "data"
			Expect(k8sClient.Update(ctx, cj)).Should(Succeed())

			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(dp), dp)).Should(Succeed())
			dp.Spec.Retries = 5
			dp.Spec.Resources = vv1.ResourceSpec{CPU: "250m", Memory: "256Mi"}
			Expect(k8sClient.Update(ctx, dp)).Should(Succeed())

			Eventually(func(g Gomega) {
				cj := &batchv1.CronJob{}
				g.Expect(k8sClient.Get(ctx, cronKey, cj)).To(Succeed())
				g.Expect(cj.Spec.JobTemplate.Spec.BackoffLimit).To(HaveValue(Equal(int32(5))))
				requests := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Requests
				g.Expect(requests.Cpu().Cmp(resource.MustParse("250m"))).To(BeZero())
				g.Expect(requests.Memory().Cmp(resource.MustParse("256Mi"))).To(BeZero())
				g.Expect(cj.Spec.Suspend).To(HaveValue(BeTrue()))
				g.Expect(cj.Spec.JobTemplate.Spec.Template.Spec.AutomountServiceAccountToken).To(HaveValue(BeFalse()))
				g.Expect(cj.Spec.JobTemplate.Spec.Template.Labels).To(HaveKeyWithValue("team", "data"))
			}, timeout, interval).Should(Succeed())
		})

		It("should report invalid resource settings without replacing the existing CronJob", func() {
			createSecret("test-secret-invalid-resources", "default")
			dp := newPipeline("test-invalid-resources", "test-bucket-invalid-resources", "test-secret-invalid-resources")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())
			pipelineKey := client.ObjectKeyFromObject(dp)
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, pipelineKey, dp)).To(Succeed())
				g.Expect(dp.Status.Phase).To(Equal(vv1.PhaseReady))
			}, timeout, interval).Should(Succeed())

			dp.Spec.Resources.CPU = "invalid"
			Expect(k8sClient.Update(ctx, dp)).Should(Succeed())

			Eventually(func(g Gomega) {
				updated := &vv1.DataPipeline{}
				g.Expect(k8sClient.Get(ctx, pipelineKey, updated)).To(Succeed())
				g.Expect(updated.Status.Phase).To(Equal(vv1.PhaseFailed))
				synced := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionDAGSynced)
				g.Expect(synced).NotTo(BeNil())
				g.Expect(synced.Status).To(Equal(metav1.ConditionFalse))
				g.Expect(synced.Message).To(ContainSubstring("spec.resources.cpu"))
			}, timeout, interval).Should(Succeed())

			cj := &batchv1.CronJob{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{
				Name: dp.Name + "-pipeline-cron", Namespace: dp.Namespace,
			}, cj)).Should(Succeed())
			requests := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Resources.Requests
			Expect(requests.Cpu().Cmp(resource.MustParse("100m"))).To(BeZero())
		})
	})

	// -------------------------------------------------------------------------
	Describe("Missing Source Secret", func() {
		It("should emit a SecretMissing event when the source secret does not exist", func() {
			// Note: do NOT create the secret for this test.
			dp := newPipeline("test-missing-secret", "test-bucket-nosecret", "this-secret-does-not-exist")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			// Pipeline should enter Failed phase because secret is missing.
			Eventually(func() string {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				return updated.Status.Phase
			}, timeout, interval).Should(Equal(vv1.PhaseFailed))

			// Check that a Warning event was emitted.
			Eventually(func() bool {
				events := &corev1.EventList{}
				_ = k8sClient.List(ctx, events, &client.ListOptions{Namespace: "default"})
				for _, e := range events.Items {
					if e.Reason == vv1.EventReasonSecretMissing &&
						e.InvolvedObject.Name == dp.Name {
						return true
					}
				}
				return false
			}, timeout, interval).Should(BeTrue(), "SecretMissing event should be emitted")
		})
	})

	// -------------------------------------------------------------------------
	Describe("Deleting a DataPipeline", func() {
		It("should leave unrelated resources with matching names unchanged", func() {
			createSecret("test-secret-name-conflict", "default")
			dp := newPipeline("test-name-conflict", "test-bucket-name-conflict", "test-secret-name-conflict")
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: dp.Name + "-pipeline-config", Namespace: dp.Namespace},
				Data:       map[string]string{"unrelated": "configuration"},
			}
			cj := &batchv1.CronJob{
				ObjectMeta: metav1.ObjectMeta{Name: dp.Name + "-pipeline-cron", Namespace: dp.Namespace},
				Spec: batchv1.CronJobSpec{
					Schedule: "0 1 * * *",
					JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
						Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers:    []corev1.Container{{Name: "unrelated", Image: "busybox"}},
						}},
					}},
				},
			}
			Expect(k8sClient.Create(ctx, cm)).Should(Succeed())
			Expect(k8sClient.Create(ctx, cj)).Should(Succeed())
			cmVersion, cjVersion := cm.ResourceVersion, cj.ResourceVersion
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			pipelineKey := client.ObjectKeyFromObject(dp)
			Eventually(func(g Gomega) {
				updated := &vv1.DataPipeline{}
				g.Expect(k8sClient.Get(ctx, pipelineKey, updated)).To(Succeed())
				g.Expect(updated.Status.Phase).To(Equal(vv1.PhaseFailed))
				ready := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionReady)
				g.Expect(ready).NotTo(BeNil())
				g.Expect(ready.Message).To(ContainSubstring("ConfigMap"))
				synced := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionDAGSynced)
				g.Expect(synced).NotTo(BeNil())
				g.Expect(synced.Message).To(ContainSubstring("CronJob"))
			}, timeout, interval).Should(Succeed())

			Expect(k8sClient.Delete(ctx, dp)).Should(Succeed())
			Eventually(func() bool {
				return apierrors.IsNotFound(k8sClient.Get(ctx, pipelineKey, &vv1.DataPipeline{}))
			}, timeout, interval).Should(BeTrue())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cj), cj)).Should(Succeed())
			Expect(cm.ResourceVersion).To(Equal(cmVersion))
			Expect(cj.ResourceVersion).To(Equal(cjVersion))
		})

		It("should clean up CronJob and ConfigMap when the pipeline is deleted", func() {
			createSecret("test-secret-delete", "default")
			dp := newPipeline("test-deletion", "test-bucket-del", "test-secret-delete")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			// Wait for resources to be created.
			Eventually(func() bool {
				cj := &batchv1.CronJob{}
				return k8sClient.Get(ctx, types.NamespacedName{
					Name: "test-deletion-pipeline-cron", Namespace: "default",
				}, cj) == nil
			}, timeout, interval).Should(BeTrue())

			// Delete the pipeline.
			Expect(k8sClient.Delete(ctx, dp)).Should(Succeed())

			// CronJob should be removed.
			Eventually(func() bool {
				cj := &batchv1.CronJob{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name: "test-deletion-pipeline-cron", Namespace: "default",
				}, cj)
				return err != nil // NotFound = deleted
			}, timeout, interval).Should(BeTrue(), "CronJob should be deleted")

			// ConfigMap should be removed.
			Eventually(func() bool {
				cm := &corev1.ConfigMap{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name: "test-deletion-pipeline-config", Namespace: "default",
				}, cm)
				return err != nil // NotFound = deleted
			}, timeout, interval).Should(BeTrue(), "ConfigMap should be deleted")
		})

		It("should remove the finalizer after cleanup", func() {
			createSecret("test-secret-fin-cleanup", "default")
			dp := newPipeline("test-finalizer-cleanup", "test-bucket-fin", "test-secret-fin-cleanup")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			// Wait for finalizer to be added.
			Eventually(func() bool {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				for _, f := range updated.Finalizers {
					if f == vv1.FinalizerName {
						return true
					}
				}
				return false
			}, timeout, interval).Should(BeTrue())

			Expect(k8sClient.Delete(ctx, dp)).Should(Succeed())

			// Pipeline should eventually be fully deleted (finalizer removed by GC).
			Eventually(func() bool {
				updated := &vv1.DataPipeline{}
				err := k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				return err != nil // resource gone
			}, timeout, interval).Should(BeTrue(), "DataPipeline should be fully deleted")
		})
	})

	// -------------------------------------------------------------------------
	Describe("Bucket provisioning error handling", func() {
		It("should enter Failed phase and set BucketCreated=False when MinIO errors", func() {
			createSecret("test-secret-minio-err", "default")

			// Inject an error into the fake MinIO client.
			fakeMinioClient.EnsureError = fmt.Errorf("minio connection refused")
			DeferCleanup(func() { fakeMinioClient.EnsureError = nil })

			dp := newPipeline("test-minio-error", "test-bucket-err", "test-secret-minio-err")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() string {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				return updated.Status.Phase
			}, timeout, interval).Should(Equal(vv1.PhaseFailed))

			updated := &vv1.DataPipeline{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)).Should(Succeed())
			cond := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionBucketCreated)
			Expect(cond).NotTo(BeNil())
			Expect(cond.Status).To(Equal(metav1.ConditionFalse))
		})
	})

	// -------------------------------------------------------------------------
	Describe("Airflow run tracking", func() {
		It("should reflect failed and successful runs and reset the failure summary", func() {
			createSecret("test-secret-runs", "default")
			dp := newPipeline("test-run-tracking", "test-bucket-runs", "test-secret-runs")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())
			key := types.NamespacedName{Name: dp.Name, Namespace: "default"}

			Eventually(func(g Gomega) {
				updated := &vv1.DataPipeline{}
				g.Expect(k8sClient.Get(ctx, key, updated)).To(Succeed())
				g.Expect(updated.Status.Phase).To(Equal(vv1.PhaseReady))
				g.Expect(updated.Status.LastRunID).To(BeEmpty())
			}, timeout, interval).Should(Succeed())

			// Annotating the pipeline triggers a reconcile without waiting for the requeue.
			poke := func(value string) {
				Eventually(func() error {
					current := &vv1.DataPipeline{}
					if err := k8sClient.Get(ctx, key, current); err != nil {
						return err
					}
					if current.Annotations == nil {
						current.Annotations = map[string]string{}
					}
					current.Annotations["test/poke"] = value
					return k8sClient.Update(ctx, current)
				}, timeout, interval).Should(Succeed())
			}

			started := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
			fakeAirflow.SetRun("test_run_tracking", &fakeairflow.DAGRun{
				DAGID: "test_run_tracking", DagRunID: "run-1", State: "failed", StartDate: &started,
			})
			poke("failed")

			Eventually(func(g Gomega) {
				updated := &vv1.DataPipeline{}
				g.Expect(k8sClient.Get(ctx, key, updated)).To(Succeed())
				g.Expect(updated.Status.Phase).To(Equal(vv1.PhaseFailed))
				g.Expect(updated.Status.LastRunID).To(Equal("run-1"))
				g.Expect(updated.Status.LastRun).NotTo(BeNil())
				cond := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionLastRunSucceeded)
				g.Expect(cond).NotTo(BeNil())
				g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
				ready := meta.FindStatusCondition(updated.Status.Conditions, vv1.ConditionReady)
				g.Expect(ready.Status).To(Equal(metav1.ConditionTrue))
			}, timeout, interval).Should(Succeed())

			// Simulate the summarizer writing a summary for the failure.
			Eventually(func() error {
				current := &vv1.DataPipeline{}
				if err := k8sClient.Get(ctx, key, current); err != nil {
					return err
				}
				current.Status.FailureSummary = "summary for run-1"
				return k8sClient.Status().Update(ctx, current)
			}, timeout, interval).Should(Succeed())

			ended := time.Now().UTC().Truncate(time.Second)
			fakeAirflow.SetRun("test_run_tracking", &fakeairflow.DAGRun{
				DAGID: "test_run_tracking", DagRunID: "run-2", State: "success", StartDate: &started, EndDate: &ended,
			})
			poke("success")

			Eventually(func(g Gomega) {
				updated := &vv1.DataPipeline{}
				g.Expect(k8sClient.Get(ctx, key, updated)).To(Succeed())
				g.Expect(updated.Status.Phase).To(Equal(vv1.PhaseReady))
				g.Expect(updated.Status.LastRunID).To(Equal("run-2"))
				g.Expect(updated.Status.LastRunState).To(Equal("success"))
				g.Expect(updated.Status.FailureSummary).To(BeEmpty())
				g.Expect(updated.Status.LastSuccessfulRun).NotTo(BeNil())
			}, timeout, interval).Should(Succeed())
		})

		It("should keep the pipeline Ready when Airflow is unreachable", func() {
			createSecret("test-secret-airflow-down", "default")
			fakeAirflow.StatusError = fmt.Errorf("connection refused")
			DeferCleanup(func() { fakeAirflow.StatusError = nil })

			dp := newPipeline("test-airflow-down", "test-bucket-airflow-down", "test-secret-airflow-down")
			Expect(k8sClient.Create(ctx, dp)).Should(Succeed())

			Eventually(func() string {
				updated := &vv1.DataPipeline{}
				_ = k8sClient.Get(ctx, types.NamespacedName{Name: dp.Name, Namespace: "default"}, updated)
				return updated.Status.Phase
			}, timeout, interval).Should(Equal(vv1.PhaseReady))
		})
	})
})
