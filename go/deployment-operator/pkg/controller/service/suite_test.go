/*
Copyright 2024.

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

package service_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"
)

// These tests use Ginkgo (BDD-style Go testing framework). Refer to
// http://onsi.github.io/ginkgo/ to learn more about Ginkgo.
var (
	testEnv         *envtest.Environment
	kClient         client.Client
	cfg             *rest.Config
	dynamicClient   dynamic.Interface
	mapper          meta.RESTMapper
	clientSet       kubernetes.Interface
	discoveryClient discovery.DiscoveryInterface

	originalKubeconfig string
	hadKubeconfig      bool
	testKubeconfig     string
)

func TestStacks(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Stack Suite")
}

var _ = BeforeSuite(func() {
	logf.SetLogger(zap.New(zap.WriteTo(GinkgoWriter), zap.UseDevMode(true)))

	By("bootstrapping test environment")
	testEnv = &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "test", "crd")},
		ErrorIfCRDPathMissing: true,
		BinaryAssetsDirectory: filepath.Join("..", "..", "bin", "k8s", fmt.Sprintf("1.28.3-%s-%s", runtime.GOOS, runtime.GOARCH)),
	}
	var err error
	cfg, err = testEnv.Start()
	Expect(err).NotTo(HaveOccurred())
	Expect(cfg).NotTo(BeNil())

	// Helm's EnvSettings follows KUBECONFIG. Point it at the test environment
	// instead of allowing the developer's active cluster configuration to leak into this suite.
	user, err := testEnv.ControlPlane.AddUser(envtest.User{Name: "helm", Groups: []string{"system:masters"}}, nil)
	Expect(err).NotTo(HaveOccurred())
	kubeconfigData, err := user.KubeConfig()
	Expect(err).NotTo(HaveOccurred())
	kubeconfig, err := os.CreateTemp("", "service-test-kubeconfig-*")
	Expect(err).NotTo(HaveOccurred())
	testKubeconfig = kubeconfig.Name()
	Expect(kubeconfig.Close()).To(Succeed())
	Expect(os.WriteFile(testKubeconfig, kubeconfigData, 0600)).To(Succeed())
	originalKubeconfig, hadKubeconfig = os.LookupEnv("KUBECONFIG")
	Expect(os.Setenv("KUBECONFIG", testKubeconfig)).To(Succeed())

	err = velerov1.AddToScheme(scheme.Scheme)
	Expect(err).NotTo(HaveOccurred())

	kClient, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())
	Expect(kClient).NotTo(BeNil())

	dynamicClient, err = dynamic.NewForConfig(cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(dynamicClient).NotTo(BeNil())

	discoveryClient, err = discovery.NewDiscoveryClientForConfig(cfg)
	Expect(err).NotTo(HaveOccurred())
	Expect(discoveryClient).NotTo(BeNil())

	f := utils.NewFactory(cfg)
	mapper, err = f.ToRESTMapper()
	Expect(err).NotTo(HaveOccurred())
	Expect(mapper).NotTo(BeNil())

	clientSet, err = f.KubernetesClientSet()
	Expect(err).NotTo(HaveOccurred())
	Expect(clientSet).NotTo(BeNil())
})

var _ = AfterSuite(func() {
	By("tearing down the test environment")
	err := testEnv.Stop()
	Expect(err).NotTo(HaveOccurred())
	Expect(os.Remove(testKubeconfig)).To(Succeed())
	if hadKubeconfig {
		Expect(os.Setenv("KUBECONFIG", originalKubeconfig)).To(Succeed())
	} else {
		Expect(os.Unsetenv("KUBECONFIG")).To(Succeed())
	}
})
