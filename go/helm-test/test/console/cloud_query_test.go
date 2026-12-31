package console_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/pluralsh/plural/go/helm-test/internal/common"
	"github.com/pluralsh/plural/go/helm-test/test/console"
)

const (
	cloudQueryContainer   = "cloud-query"
	cloudQueryDBContainer = "cloud-query-db"
	kindHPA               = "HorizontalPodAutoscaler"
	groupAutoscaling      = "autoscaling"
)

func cloudQueryHPAKey(chartEntry console.ChartEntry) common.ManifestKey {
	return common.ManifestKey{
		Name:      chartEntry.ReleaseName + "-cloud-query",
		GroupKind: schema.GroupKind{Group: groupAutoscaling, Kind: kindHPA},
	}
}

var _ = Describe("Cloud Query", func() {
	for _, chartEntry := range console.Charts() {
		Context(chartEntry.Name+" with cloud query autoscaling enabled", Ordered, func() {
			var (
				err        error
				manifests  common.ManifestMap
				hpa        autoscalingv2.HorizontalPodAutoscaler
				deployment appsv1.Deployment
				resources  = chartEntry.Resources()

				values = map[string]interface{}{
					"cloudQuery": map[string]interface{}{
						"autoscaling": map[string]interface{}{
							"enabled":                           true,
							"targetCPUUtilizationPercentage":    75,
							"targetMemoryUtilizationPercentage": 65,
						},
					},
				}
			)

			BeforeAll(func() {
				manifests, err = chartEntry.Load(values)
				Expect(err).NotTo(HaveOccurred())

				rawHPA, exists := manifests[cloudQueryHPAKey(chartEntry).String()]
				Expect(exists).To(BeTrue())
				err = runtime.DefaultUnstructuredConverter.FromUnstructured(rawHPA.UnstructuredContent(), &hpa)
				Expect(err).NotTo(HaveOccurred())

				rawDeployment, exists := manifests[resources.CloudQuery.Deployment.String()]
				Expect(exists).To(BeTrue())
				err = runtime.DefaultUnstructuredConverter.FromUnstructured(rawDeployment.UnstructuredContent(), &deployment)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should target the cloud-query deployment", func() {
				ref := hpa.Spec.ScaleTargetRef
				key := common.ManifestKey{
					Name:      ref.Name,
					GroupKind: schema.GroupKind{Group: schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind).Group, Kind: ref.Kind},
				}

				Expect(ref.APIVersion).To(Equal("apps/v1"))
				Expect(ref.Kind).To(Equal(common.KindDeployment))
				Expect(ref.Name).To(Equal(deployment.Name))
				Expect(key.String()).To(Equal(resources.CloudQuery.Deployment.String()))
				Expect(ref.Name).NotTo(Equal(resources.Console.Deployment.Name))
			})

			It("should scale on the cloud-query container metrics", func() {
				Expect(hpa.Spec.Metrics).To(HaveLen(2))

				byName := map[corev1.ResourceName]autoscalingv2.MetricSpec{}
				for _, metric := range hpa.Spec.Metrics {
					Expect(metric.Type).To(Equal(autoscalingv2.ContainerResourceMetricSourceType))
					Expect(metric.Resource).To(BeNil())
					Expect(metric.ContainerResource).NotTo(BeNil())
					Expect(metric.ContainerResource.Container).To(Equal(cloudQueryContainer))
					Expect(metric.ContainerResource.Target.Type).To(Equal(autoscalingv2.UtilizationMetricType))
					byName[metric.ContainerResource.Name] = metric
				}

				Expect(byName).To(HaveKey(corev1.ResourceCPU))
				Expect(byName[corev1.ResourceCPU].ContainerResource.Target.AverageUtilization).To(HaveValue(BeEquivalentTo(75)))
				Expect(byName).To(HaveKey(corev1.ResourceMemory))
				Expect(byName[corev1.ResourceMemory].ContainerResource.Target.AverageUtilization).To(HaveValue(BeEquivalentTo(65)))
			})

			It("should scale a container that has resource requests", func() {
				var container *corev1.Container
				for i := range deployment.Spec.Template.Spec.Containers {
					if deployment.Spec.Template.Spec.Containers[i].Name == cloudQueryContainer {
						container = &deployment.Spec.Template.Spec.Containers[i]
					}
				}

				Expect(container).NotTo(BeNil())
				Expect(container.Resources.Requests).To(HaveKey(corev1.ResourceCPU))
				Expect(container.Resources.Requests).To(HaveKey(corev1.ResourceMemory))
			})
		})

		Context(chartEntry.Name+" with cloud query autoscaling disabled", Ordered, func() {
			var (
				err       error
				manifests common.ManifestMap
				resources = chartEntry.Resources()
			)

			BeforeAll(func() {
				manifests, err = chartEntry.Load(map[string]interface{}{})
				Expect(err).NotTo(HaveOccurred())
			})

			It("should not render a cloud-query HPA", func() {
				Expect(manifests).NotTo(HaveKey(cloudQueryHPAKey(chartEntry).String()))
				for _, manifest := range manifests {
					Expect(manifest.GetKind()).NotTo(Equal(kindHPA))
				}
			})

			It("should still render the cloud-query deployment", func() {
				Expect(manifests).To(HaveKey(resources.CloudQuery.Deployment.String()))
			})
		})

		Context(chartEntry.Name+" with custom cloud query database resources", Ordered, func() {
			var (
				err        error
				manifests  common.ManifestMap
				deployment appsv1.Deployment
				resources  = chartEntry.Resources()

				values = map[string]interface{}{
					"cloudQuery": map[string]interface{}{
						"database": map[string]interface{}{
							"resources": map[string]interface{}{
								"requests": map[string]interface{}{
									"cpu":    "200m",
									"memory": "512Mi",
								},
							},
						},
					},
				}
			)

			BeforeAll(func() {
				manifests, err = chartEntry.Load(values)
				Expect(err).NotTo(HaveOccurred())

				rawDeployment, exists := manifests[resources.CloudQuery.Deployment.String()]
				Expect(exists).To(BeTrue())
				err = runtime.DefaultUnstructuredConverter.FromUnstructured(rawDeployment.UnstructuredContent(), &deployment)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should apply the configured resources to the cloud-query-db container", func() {
				var db *corev1.Container
				for i := range deployment.Spec.Template.Spec.Containers {
					if deployment.Spec.Template.Spec.Containers[i].Name == cloudQueryDBContainer {
						db = &deployment.Spec.Template.Spec.Containers[i]
					}
				}

				Expect(db).NotTo(BeNil())
				Expect(db.Resources.Limits).To(BeEmpty())
				Expect(db.Resources.Requests.Cpu().Cmp(resource.MustParse("200m"))).To(BeZero())
				Expect(db.Resources.Requests.Memory().Cmp(resource.MustParse("512Mi"))).To(BeZero())
			})
		})

		Context(chartEntry.Name+" with default cloud query database resources", Ordered, func() {
			var (
				err        error
				manifests  common.ManifestMap
				deployment appsv1.Deployment
			)

			BeforeAll(func() {
				manifests, err = chartEntry.Load(map[string]interface{}{})
				Expect(err).NotTo(HaveOccurred())

				rawDeployment, exists := manifests[chartEntry.Resources().CloudQuery.Deployment.String()]
				Expect(exists).To(BeTrue())
				err = runtime.DefaultUnstructuredConverter.FromUnstructured(rawDeployment.UnstructuredContent(), &deployment)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should request resources on the cloud-query-db container", func() {
				var db *corev1.Container
				for i := range deployment.Spec.Template.Spec.Containers {
					if deployment.Spec.Template.Spec.Containers[i].Name == cloudQueryDBContainer {
						db = &deployment.Spec.Template.Spec.Containers[i]
					}
				}

				Expect(db).NotTo(BeNil())
				Expect(db.Resources.Requests.Cpu().Cmp(resource.MustParse("50m"))).To(BeZero())
				Expect(db.Resources.Requests.Memory().Cmp(resource.MustParse("128Mi"))).To(BeZero())
				Expect(db.Resources.Limits).To(BeEmpty())
			})
		})
	}
})
