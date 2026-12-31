package console_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/pluralsh/plural/go/helm-test/internal/common"
	"github.com/pluralsh/plural/go/helm-test/test/console"
)

var nexusService = common.ManifestKey{
	Name: "console-nexus",
	GroupKind: schema.GroupKind{
		Group: common.GroupCore,
		Kind:  common.KindService,
	},
}

var _ = Describe("Nexus service", func() {
	for _, chartEntry := range console.Charts() {
		render := func(service map[string]interface{}) corev1.Service {
			aiProxy := map[string]interface{}{"enabled": true}
			if service != nil {
				aiProxy["service"] = service
			}
			manifests, err := chartEntry.Load(map[string]interface{}{"aiProxy": aiProxy})
			Expect(err).NotTo(HaveOccurred())

			raw, exists := manifests[nexusService.String()]
			Expect(exists).To(BeTrue())
			var svc corev1.Service
			Expect(runtime.DefaultUnstructuredConverter.FromUnstructured(raw.UnstructuredContent(), &svc)).To(Succeed())
			Expect(svc.Spec.Ports).To(HaveLen(1))
			return svc
		}

		Context(chartEntry.Name, func() {
			It("is a ClusterIP service by default", func() {
				svc := render(nil)
				Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
				Expect(svc.Spec.Ports[0].Port).To(BeEquivalentTo(8080))
				Expect(svc.Spec.Ports[0].NodePort).To(BeZero())
			})

			It("can be a NodePort service, on a node port Kubernetes picks", func() {
				svc := render(map[string]interface{}{"type": "NodePort"})
				Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeNodePort))
				Expect(svc.Spec.Ports[0].NodePort).To(BeZero())
			})

			It("can be a NodePort service on a fixed node port", func() {
				svc := render(map[string]interface{}{"type": "NodePort", "nodePort": 30080})
				Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeNodePort))
				Expect(svc.Spec.Ports[0].NodePort).To(BeEquivalentTo(30080))
			})

			It("ignores a node port while it's a ClusterIP service", func() {
				svc := render(map[string]interface{}{"nodePort": 30080})
				Expect(svc.Spec.Type).To(Equal(corev1.ServiceTypeClusterIP))
				Expect(svc.Spec.Ports[0].NodePort).To(BeZero())
			})
		})
	}
})
