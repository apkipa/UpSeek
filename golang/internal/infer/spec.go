package infer

import (
	"errors"
	"fmt"
)

const (
	DriverLocalPython  = "local_python"
	DriverOpenAICompat = "openai_compat"
	DriverBailian      = "bailian"
	DriverStub         = "stub"

	DefaultEmbedDim   = 2048
	DefaultBatchSize  = 32
	BailianMaxBatches = 10
)

// EffectiveBatchSize clamps batchSize for the target visual driver (§4.1).
func EffectiveBatchSize(driver string, batchSize int) int {
	if driver == DriverBailian {
		if batchSize <= 0 || batchSize > BailianMaxBatches {
			return BailianMaxBatches
		}
		return batchSize
	}
	if batchSize > 0 {
		return batchSize
	}
	return DefaultBatchSize
}

// BuildEmbedder instantiates an Embedder from a stateless WorkMessage snapshot.
func BuildEmbedder(space, driver, endpoint, credential, model string, dim int) (Embedder, error) {
	if space == "" {
		return nil, errors.New("infer: visual spec missing space")
	}
	if dim <= 0 {
		dim = DefaultEmbedDim
	}
	switch driver {
	case DriverStub:
		return NewStubEmbedder(dim), nil
	case DriverLocalPython, DriverOpenAICompat, DriverBailian:
		if endpoint == "" {
			return nil, fmt.Errorf("infer: visual model %q needs an endpoint", space)
		}
		if model == "" {
			model = space
		}
		return NewHTTPEmbedder(endpoint, model, dim, credential, driver), nil
	default:
		return nil, fmt.Errorf("infer: unsupported visual driver %q for %s", driver, space)
	}
}

// BuildASR instantiates an ASRClient from a stateless WorkMessage snapshot.
func BuildASR(driver, endpoint string) (*ASRClient, error) {
	if driver != DriverLocalPython {
		return nil, fmt.Errorf("infer: asr driver %q is not supported (want %s)", driver, DriverLocalPython)
	}
	if endpoint == "" {
		return nil, errors.New("infer: asr endpoint is empty")
	}
	return NewASR(endpoint), nil
}

// BuildLLM instantiates an LLMClient from a stateless WorkMessage snapshot.
func BuildLLM(driver, endpoint, credential, model string, durationSec int) (LLMClient, error) {
	switch driver {
	case DriverStub:
		return NewStubLLM(durationSec), nil
	case DriverOpenAICompat, DriverBailian, DriverLocalPython:
		if endpoint == "" {
			return nil, fmt.Errorf("infer: llm driver %q needs an endpoint", driver)
		}
		if model == "" {
			model = driver
		}
		return NewHTTPLLM(endpoint, credential, model), nil
	default:
		return nil, fmt.Errorf("infer: unsupported llm driver %q", driver)
	}
}
