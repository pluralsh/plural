package template

import (
	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/polly/template"
)

func renderTpl(input []byte, svc *console.ServiceDeploymentForAgent) ([]byte, error) {
	bindings := map[string]interface{}{
		"Configuration": configMap(svc),
		"Cluster":       clusterConfiguration(svc.Cluster),
		"Contexts":      contexts(svc),
		"Imports":       imports(svc),
		"Service":       serviceConfiguration(svc),
	}

	return template.RenderTpl(input, bindings)
}
