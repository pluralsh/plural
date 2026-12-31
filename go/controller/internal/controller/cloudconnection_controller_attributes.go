package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/samber/lo"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

func (r *CloudConnectionReconciler) toCloudConnectionAttributes(ctx context.Context, connection v1alpha1.CloudConnection) (*console.CloudConnectionAttributes, error) {
	switch connection.Spec.Provider {
	case v1alpha1.AWS:
		return r.toCloudConnectionAWSSettingsAttributes(ctx, connection.Spec.Configuration.AWS)
	case v1alpha1.Azure:
		return r.toCloudConnectionAzureSettingsAttributes(ctx, connection.Spec.Configuration.Azure)
	case v1alpha1.GCP:
		return r.toCloudConnectionGCPSettingsAttributes(ctx, connection.Spec.Configuration.GCP)
	case v1alpha1.Vsphere:
		return r.toCloudConnectionVsphereSettingsAttributes(ctx, connection.Spec.Configuration.Vsphere)
	}

	return nil, fmt.Errorf("unsupported cloud: %q", connection.Spec.Provider)
}

func (r *CloudConnectionReconciler) toCloudConnectionVsphereSettingsAttributes(ctx context.Context, vsphere *v1alpha1.VsphereCloudConnection) (*console.CloudConnectionAttributes, error) {
	secret, err := utils.GetSecret(ctx, r.Client, &corev1.SecretReference{Name: vsphere.Password.Name, Namespace: vsphere.Password.Namespace})
	if err != nil {
		return nil, err
	}
	password, exists := secret.Data[vsphere.Password.Key]
	if !exists {
		return nil, fmt.Errorf("%q key does not exist in referenced vSphere secret", vsphere.Password.Key)
	}
	return &console.CloudConnectionAttributes{
		Provider: console.ProviderVsphere,
		Configuration: console.CloudConnectionConfigurationAttributes{
			Vsphere: &console.VsphereCloudConnectionAttributes{
				Server:             vsphere.Server,
				User:               vsphere.User,
				Password:           string(password),
				AllowUnverifiedSsl: vsphere.AllowUnverifiedSsl,
			},
		},
	}, nil
}

func (r *CloudConnectionReconciler) toCloudConnectionAzureSettingsAttributes(ctx context.Context, azure *v1alpha1.AzureCloudConnection) (*console.CloudConnectionAttributes, error) {
	secret, err := utils.GetSecret(ctx, r.Client, &corev1.SecretReference{Name: azure.ClientSecret.Name, Namespace: azure.ClientSecret.Namespace})
	if err != nil {
		return nil, err
	}
	clientSecret, exists := secret.Data[azure.ClientSecret.Key]
	if !exists {
		return nil, fmt.Errorf("%q key does not exist in referenced Azure secret", azure.ClientSecret.Key)
	}
	return &console.CloudConnectionAttributes{
		Provider: console.ProviderAzure,
		Configuration: console.CloudConnectionConfigurationAttributes{
			Azure: &console.AzureCloudConnectionAttributes{
				SubscriptionID: azure.SubscriptionId,
				TenantID:       azure.TenantId,
				ClientID:       azure.ClientId,
				ClientSecret:   string(clientSecret),
			},
		},
	}, nil
}

func (r *CloudConnectionReconciler) toCloudConnectionGCPSettingsAttributes(ctx context.Context, gcp *v1alpha1.GCPCloudConnection) (*console.CloudConnectionAttributes, error) {
	secret, err := utils.GetSecret(ctx, r.Client, &corev1.SecretReference{Name: gcp.ServiceAccountKey.Name, Namespace: gcp.ServiceAccountKey.Namespace})
	if err != nil {
		return nil, err
	}
	serviceAccountKey, exists := secret.Data[gcp.ServiceAccountKey.Key]
	if !exists {
		return nil, fmt.Errorf("%q key does not exist in referenced GCP secret", gcp.ServiceAccountKey.Key)
	}
	return &console.CloudConnectionAttributes{
		Provider: console.ProviderGCP,
		Configuration: console.CloudConnectionConfigurationAttributes{
			GCP: &console.GCPCloudConnectionAttributes{
				ServiceAccountKey: string(serviceAccountKey),
				ProjectID:         gcp.ProjectId,
			},
		},
	}, nil
}

func (r *CloudConnectionReconciler) toCloudConnectionAWSSettingsAttributes(ctx context.Context, aws *v1alpha1.AWSCloudConnection) (*console.CloudConnectionAttributes, error) {
	secret, err := utils.GetSecret(ctx, r.Client, &corev1.SecretReference{Name: aws.SecretAccessKey.Name, Namespace: aws.SecretAccessKey.Namespace})
	if err != nil {
		return nil, err
	}
	secretAccessKey, exists := secret.Data[aws.SecretAccessKey.Key]
	if !exists {
		return nil, fmt.Errorf("%q key does not exist in referenced AWS secret", aws.SecretAccessKey.Key)
	}

	return &console.CloudConnectionAttributes{
		Provider: console.ProviderAWS,
		Configuration: console.CloudConnectionConfigurationAttributes{
			AWS: &console.AWSCloudConnectionAttributes{
				AccessKeyID:     new(aws.AccessKeyId),
				SecretAccessKey: new(string(secretAccessKey)),
				Region:          aws.Region,
				Regions:         lo.ToSlicePtr(aws.Regions),
			},
		},
	}, nil
}
