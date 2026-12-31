package main

import (
	"net/http"
	"os"

	"github.com/gorilla/mux"
	"k8s.io/klog/v2"

	"github.com/pluralsh/plural/go/ai-proxy/api"
	"github.com/pluralsh/plural/go/ai-proxy/api/ollama"
	"github.com/pluralsh/plural/go/ai-proxy/api/openai"
	"github.com/pluralsh/plural/go/ai-proxy/args"
	"github.com/pluralsh/plural/go/ai-proxy/environment"
	"github.com/pluralsh/plural/go/ai-proxy/internal/helpers"
	"github.com/pluralsh/plural/go/ai-proxy/internal/log"
	"github.com/pluralsh/plural/go/ai-proxy/proxy"
)

func main() {
	klog.V(log.LogLevelMinimal).InfoS("Starting AI Proxy", "provider", args.Provider(), "version", environment.Version, "commit", environment.Commit)

	router := mux.NewRouter()
	tokenRotator := helpers.NewRoundRobinTokenRotator(args.ProviderTokens())

	p, err := proxy.NewOllamaTranslationProxy(args.Provider(), args.ProviderHost(), args.ProviderServiceAccount(), tokenRotator)
	if err == nil {
		router.HandleFunc(ollama.EndpointChat, p.Proxy())
	} else if args.Provider() != api.ProviderBedrock {
		klog.ErrorS(err, "Could not create proxy")
		os.Exit(1)
	}

	if args.OpenAICompatible() {
		overlays := args.Overlays()
		op, err := proxy.NewOpenAIProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator, overlays)
		if err != nil {
			klog.ErrorS(err, "Could not create proxy")
			os.Exit(1)
		}
		ep, err := proxy.NewOpenAIEmbeddingsProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator, overlays)
		if err != nil {
			klog.ErrorS(err, "Could not create embedding proxy")
			os.Exit(1)
		}
		router.HandleFunc(openai.EndpointChat, op.Proxy())
		router.HandleFunc(openai.EndpointResponses, op.Proxy())
		router.HandleFunc(openai.EndpointEmbeddings, ep.Proxy())

		if args.Provider() == api.ProviderOpenAI {
			aud, err := proxy.NewOpenAIAudioProxy(args.Provider(), args.ProviderHost(), args.ProviderAwsRegion(), tokenRotator)
			if err != nil {
				klog.ErrorS(err, "Could not create OpenAI audio proxy")
				os.Exit(1)
			}
			router.HandleFunc(openai.EndpointAudioTranscriptions, aud.Proxy())
			router.HandleFunc(openai.EndpointAudioTranslations, aud.Proxy())
		}
	}

	klog.V(log.LogLevelMinimal).InfoS("Listening and serving HTTP", "address", args.Address())
	if err := http.ListenAndServe(args.Address(), router); err != nil {
		klog.ErrorS(err, "Could not run the router")
		os.Exit(1)
	}
}
