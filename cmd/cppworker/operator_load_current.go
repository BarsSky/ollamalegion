package main

import (
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

func operatorLoadOrCurrentR1115(req *types.OperatorLoadOptions, current *cppbackend.ModelInfo) *types.OperatorLoadOptions {
	if req != nil {
		return req.Clone()
	}
	if current != nil && current.OperatorLoad != nil {
		return current.OperatorLoad.Clone()
	}
	return nil
}
