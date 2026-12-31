package controller_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	"github.com/stretchr/testify/mock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	gqlclient "github.com/pluralsh/plural/go/client"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/controller"
	common "github.com/pluralsh/plural/go/controller/internal/test/common"
	"github.com/pluralsh/plural/go/controller/internal/test/mocks"
)

var _ = Describe("CloudConnection Controller", Ordered, func() {
	Context("when reconciling resource", func() {
		const (
			connectionName              = "connection-name"
			connectionSecretName        = "connection-credentials"
			vsphereConnectionSecretName = "vsphere-connection-credentials"
			namespace                   = "default"
			connectionConsoleID         = "123"
			vsphereConnectionName       = "vsphere-connection"
			vsphereConnectionConsoleID  = "vsphere-connection-console-id"
			readonlyConnectionName      = "readonly-connection"
			readonlyConnectionConsoleID = "readonly-connection-console-id"
		)

		ctx := context.Background()
		namespacedName := types.NamespacedName{Name: connectionName, Namespace: namespace}
		vsphereNamespacedName := types.NamespacedName{Name: vsphereConnectionName, Namespace: namespace}
		readonlyNamespacedName := types.NamespacedName{Name: readonlyConnectionName, Namespace: namespace}

		BeforeAll(func() {
			By("Creating connection secret")
			Expect(common.MaybeCreate(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      connectionSecretName,
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"applicationCredentials": []byte("mock"),
				},
			}, nil)).To(Succeed())

			By("Creating vSphere connection secret")
			Expect(common.MaybeCreate(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      vsphereConnectionSecretName,
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"password": []byte("vsphere-password"),
				},
			}, nil)).To(Succeed())

			By("Creating connection")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      connectionName,
					Namespace: namespace,
				},
				Spec: v1alpha1.CloudConnectionSpec{
					Name:     lo.ToPtr(connectionName),
					Provider: v1alpha1.AWS,
					Configuration: v1alpha1.CloudConnectionConfiguration{
						AWS: &v1alpha1.AWSCloudConnection{
							AccessKeyId: "123",
							SecretAccessKey: v1alpha1.ObjectKeyReference{
								Name:      connectionSecretName,
								Namespace: namespace,
								Key:       "applicationCredentials",
							},
							Region:  lo.ToPtr("test"),
							Regions: []string{"test", "test2"},
						},
					},
				},
			}, func(p *v1alpha1.CloudConnection) {
				p.Status.ID = lo.ToPtr(connectionConsoleID)
			})).To(Succeed())

			By("Creating vSphere connection")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      vsphereConnectionName,
					Namespace: namespace,
				},
				Spec: v1alpha1.CloudConnectionSpec{
					Name:     lo.ToPtr(vsphereConnectionName),
					Provider: v1alpha1.Vsphere,
					Configuration: v1alpha1.CloudConnectionConfiguration{
						Vsphere: &v1alpha1.VsphereCloudConnection{
							Server:             "https://vcenter.example.com/sdk",
							User:               "administrator@vsphere.local",
							AllowUnverifiedSsl: lo.ToPtr(true),
							Password: v1alpha1.ObjectKeyReference{
								Name:      vsphereConnectionSecretName,
								Namespace: namespace,
								Key:       "password",
							},
						},
					},
				},
			}, nil)).To(Succeed())

			By("Creating readonly connection")
			Expect(common.MaybeCreate(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      readonlyConnectionName,
					Namespace: namespace,
				},
				Spec: v1alpha1.CloudConnectionSpec{
					Provider: v1alpha1.AWS,
					Name:     lo.ToPtr(readonlyConnectionName),
				},
			}, nil)).To(Succeed())
		})

		AfterAll(func() {
			By("Cleanup connection")
			connection := &v1alpha1.CloudConnection{}
			err := k8sClient.Get(ctx, namespacedName, connection)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, connection)).To(Succeed())

			By("Cleanup vSphere connection")
			vsphereConnection := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, vsphereNamespacedName, vsphereConnection)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, vsphereConnection)).To(Succeed())

			By("Cleanup readonly connection")
			readonlyProvider := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, readonlyNamespacedName, readonlyProvider)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, readonlyProvider)).To(Succeed())

			By("Cleanup secret")
			secret := &corev1.Secret{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: connectionSecretName, Namespace: namespace}, secret)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, secret)).To(Succeed())

			By("Cleanup vSphere secret")
			vsphereSecret := &corev1.Secret{}
			err = k8sClient.Get(ctx, types.NamespacedName{Name: vsphereConnectionSecretName, Namespace: namespace}, vsphereSecret)
			Expect(err).NotTo(HaveOccurred())
			Expect(k8sClient.Delete(ctx, vsphereSecret)).To(Succeed())
		})

		It("should successfully reconcile connection", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, connectionName))
			fakeConsoleClient.On("GetUser", mock.Anything).Return(&gqlclient.UserFragment{ID: "id"}, nil)
			fakeConsoleClient.On("IsCloudConnection", mock.Anything, mock.AnythingOfType("string")).Return(false, nil)
			fakeConsoleClient.On("UpdateCloudConnection", mock.Anything, connectionConsoleID, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, connectionName))
			fakeConsoleClient.On("UpsertCloudConnection", mock.Anything, mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   connectionConsoleID,
				Name: connectionName,
			}, nil)

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: namespacedName})
			Expect(err).NotTo(HaveOccurred())

			connection := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, namespacedName, connection)
			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(connection.Status)).To(Equal(common.SanitizeStatusConditions(v1alpha1.Status{
				ID:  lo.ToPtr(connectionConsoleID),
				SHA: lo.ToPtr("7K5Q3Y4AUAKHS7RBQNI2FZP7H7QZQCLCQJEG73Y2GBEQHWJDHVOQ===="),
				Conditions: []metav1.Condition{
					{
						Type:   v1alpha1.ReadonlyConditionType.String(),
						Status: metav1.ConditionFalse,
						Reason: v1alpha1.ReadonlyConditionReason.String(),
					},
					{
						Type:   v1alpha1.ReadyConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.ReadyConditionType.String(),
					},
					{
						Type:   v1alpha1.SynchronizedConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.SynchronizedConditionReason.String(),
					},
				},
			})))
		})

		It("should successfully reconcile vSphere connection", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, vsphereConnectionName))
			fakeConsoleClient.On("GetUser", mock.Anything).Return(&gqlclient.UserFragment{ID: "id"}, nil)
			fakeConsoleClient.On("IsCloudConnection", mock.Anything, mock.AnythingOfType("string")).Return(false, nil)
			fakeConsoleClient.On("UpsertCloudConnection", mock.Anything, mock.Anything).
				Run(func(args mock.Arguments) {
					attributes := args.Get(1).(gqlclient.CloudConnectionAttributes)
					Expect(attributes.Name).To(Equal(vsphereConnectionName))
					Expect(attributes.Provider).To(Equal(gqlclient.ProviderVsphere))
					Expect(attributes.Configuration.Vsphere).NotTo(BeNil())
					Expect(attributes.Configuration.Vsphere.Server).To(Equal("https://vcenter.example.com/sdk"))
					Expect(attributes.Configuration.Vsphere.User).To(Equal("administrator@vsphere.local"))
					Expect(attributes.Configuration.Vsphere.Password).To(Equal("vsphere-password"))
					Expect(attributes.Configuration.Vsphere.AllowUnverifiedSsl).To(Equal(lo.ToPtr(true)))
				}).
				Return(&gqlclient.CloudConnectionFragment{
					ID:   vsphereConnectionConsoleID,
					Name: vsphereConnectionName,
				}, nil)

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: vsphereNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			connection := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, vsphereNamespacedName, connection)
			Expect(err).NotTo(HaveOccurred())
			Expect(connection.Status.GetID()).To(Equal(vsphereConnectionConsoleID))
			Expect(connection.Status.IsReadonly()).To(BeFalse())
			Expect(connection.Status.IsStatusConditionTrue(v1alpha1.ReadyConditionType)).To(BeTrue())
			Expect(connection.Status.IsStatusConditionTrue(v1alpha1.SynchronizedConditionType)).To(BeTrue())
		})

		It("should successfully reconcile and update previously created connection", func() {
			Expect(common.MaybePatch(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{Name: connectionName, Namespace: namespace},
			}, func(p *v1alpha1.CloudConnection) {
				p.Status.SHA = lo.ToPtr("diff-sha")
			})).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, lo.ToPtr(connectionConsoleID), mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   connectionConsoleID,
				Name: connectionName,
			}, nil)
			fakeConsoleClient.On("GetUser", mock.Anything).Return(&gqlclient.UserFragment{ID: "id"}, nil)
			fakeConsoleClient.On("IsCloudConnection", mock.Anything, mock.AnythingOfType("string")).Return(false, nil)
			fakeConsoleClient.On("UpdateCloudConnection", mock.Anything, connectionConsoleID, mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   connectionConsoleID,
				Name: connectionName,
			}, nil)

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: namespacedName})
			Expect(err).NotTo(HaveOccurred())

			connection := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, namespacedName, connection)
			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(connection.Status)).To(Equal(common.SanitizeStatusConditions(v1alpha1.Status{
				ID:  lo.ToPtr(connectionConsoleID),
				SHA: lo.ToPtr("7K5Q3Y4AUAKHS7RBQNI2FZP7H7QZQCLCQJEG73Y2GBEQHWJDHVOQ===="),
				Conditions: []metav1.Condition{
					{
						Type:   v1alpha1.ReadyConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.ReadyConditionType.String(),
					},
					{
						Type:   v1alpha1.ReadonlyConditionType.String(),
						Status: metav1.ConditionFalse,
						Reason: v1alpha1.ReadonlyConditionReason.String(),
					},
					{
						Type:   v1alpha1.SynchronizedConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.SynchronizedConditionReason.String(),
					},
				},
			})))
		})

		It("should update managed connection even when a Console connection exists by name", func() {
			const managedName = "managed-existing-connection"
			const managedID = "managed-existing-connection-id"
			const managedSecret = "managed-existing-connection-secret"

			Expect(common.MaybeCreate(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      managedSecret,
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"secretAccessKey": []byte("managed-secret-key"),
				},
			}, nil)).To(Succeed())

			Expect(common.MaybeCreate(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      managedName,
					Namespace: namespace,
				},
				Spec: v1alpha1.CloudConnectionSpec{
					Name:     lo.ToPtr(managedName),
					Provider: v1alpha1.AWS,
					Configuration: v1alpha1.CloudConnectionConfiguration{
						AWS: &v1alpha1.AWSCloudConnection{
							AccessKeyId: "managed-access-key",
							SecretAccessKey: v1alpha1.ObjectKeyReference{
								Name:      managedSecret,
								Namespace: namespace,
								Key:       "secretAccessKey",
							},
						},
					},
				},
			}, func(p *v1alpha1.CloudConnection) {
				p.Status.ID = lo.ToPtr(managedID)
				p.Status.SHA = lo.ToPtr("old-sha")
			})).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetUser", mock.Anything).Return(&gqlclient.UserFragment{ID: "id"}, nil)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, lo.ToPtr(managedID), mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   managedID,
				Name: managedName,
			}, nil)
			fakeConsoleClient.On("UpdateCloudConnection", mock.Anything, managedID, mock.MatchedBy(func(attrs gqlclient.CloudConnectionAttributes) bool {
				return attrs.Name == managedName
			})).Return(&gqlclient.CloudConnectionFragment{
				ID:   managedID,
				Name: managedName,
			}, nil)

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: managedName, Namespace: namespace}})
			Expect(err).NotTo(HaveOccurred())

			connection := &v1alpha1.CloudConnection{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: managedName, Namespace: namespace}, connection)).To(Succeed())
			Expect(connection.Status.GetID()).To(Equal(managedID))
			Expect(connection.Status.IsReadonly()).To(BeFalse())
			Expect(connection.Status.IsStatusConditionTrue(v1alpha1.ReadyConditionType)).To(BeTrue())
			Expect(connection.Status.IsStatusConditionTrue(v1alpha1.SynchronizedConditionType)).To(BeTrue())
		})

		It("should not add an owner reference to referenced credential secret", func() {
			const unownedConnectionName = "unowned-secret-connection"
			const unownedSecretName = "unowned-secret-credentials"
			const unownedConnectionID = "unowned-secret-connection-id"

			Expect(common.MaybeCreate(k8sClient, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      unownedSecretName,
					Namespace: namespace,
				},
				Data: map[string][]byte{
					"secretAccessKey": []byte("unowned-secret-key"),
				},
			}, nil)).To(Succeed())

			Expect(common.MaybeCreate(k8sClient, &v1alpha1.CloudConnection{
				ObjectMeta: metav1.ObjectMeta{
					Name:      unownedConnectionName,
					Namespace: namespace,
				},
				Spec: v1alpha1.CloudConnectionSpec{
					Name:     lo.ToPtr(unownedConnectionName),
					Provider: v1alpha1.AWS,
					Configuration: v1alpha1.CloudConnectionConfiguration{
						AWS: &v1alpha1.AWSCloudConnection{
							AccessKeyId: "unowned-access-key",
							SecretAccessKey: v1alpha1.ObjectKeyReference{
								Name:      unownedSecretName,
								Namespace: namespace,
								Key:       "secretAccessKey",
							},
						},
					},
				},
			}, nil)).To(Succeed())

			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, mock.Anything, mock.Anything).Return(nil, errors.NewNotFound(schema.GroupResource{}, unownedConnectionName))
			fakeConsoleClient.On("GetUser", mock.Anything).Return(&gqlclient.UserFragment{ID: "id"}, nil)
			fakeConsoleClient.On("UpsertCloudConnection", mock.Anything, mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   unownedConnectionID,
				Name: unownedConnectionName,
			}, nil)

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: unownedConnectionName, Namespace: namespace}})
			Expect(err).NotTo(HaveOccurred())

			secret := &corev1.Secret{}
			Expect(k8sClient.Get(ctx, types.NamespacedName{Name: unownedSecretName, Namespace: namespace}, secret)).To(Succeed())
			Expect(secret.OwnerReferences).To(BeEmpty())
		})

		It("should successfully reconcile readonly connection", func() {
			fakeConsoleClient := mocks.NewConsoleClientMock(mocks.TestingT)
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, mock.Anything, mock.Anything).Return(nil, nil).Once()
			fakeConsoleClient.On("GetCloudConnection", mock.Anything, mock.Anything, mock.Anything).Return(&gqlclient.CloudConnectionFragment{
				ID:   readonlyConnectionConsoleID,
				Name: connectionName,
			}, nil).Once()

			controllerReconciler := &controller.CloudConnectionReconciler{
				Client:        k8sClient,
				Scheme:        k8sClient.Scheme(),
				ConsoleClient: fakeConsoleClient,
			}

			_, err := controllerReconciler.Reconcile(ctx, reconcile.Request{NamespacedName: readonlyNamespacedName})
			Expect(err).NotTo(HaveOccurred())

			connection := &v1alpha1.CloudConnection{}
			err = k8sClient.Get(ctx, readonlyNamespacedName, connection)
			Expect(err).NotTo(HaveOccurred())
			Expect(common.SanitizeStatusConditions(connection.Status)).To(Equal(common.SanitizeStatusConditions(v1alpha1.Status{
				ID:       lo.ToPtr(readonlyConnectionConsoleID),
				ReadOnly: true,
				Conditions: []metav1.Condition{
					{
						Type:    v1alpha1.ReadonlyConditionType.String(),
						Status:  metav1.ConditionTrue,
						Reason:  v1alpha1.ReadonlyConditionReason.String(),
						Message: v1alpha1.ReadonlyTrueConditionMessage.String(),
					},
					{
						Type:   v1alpha1.SynchronizedConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.SynchronizedConditionReason.String(),
					},
					{
						Type:   v1alpha1.ReadyConditionType.String(),
						Status: metav1.ConditionTrue,
						Reason: v1alpha1.ReadyConditionType.String(),
					},
				},
			})))
		})
	})
})
