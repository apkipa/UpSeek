package tasks

import (
	"reflect"
	"testing"
)

func TestYShapedDAGTopology(t *testing.T) {
	if got := ChildrenOf(TypeFetch); !reflect.DeepEqual(got, []string{TypeASR, TypeVisual}) {
		t.Fatalf("ChildrenOf(FETCH) = %v", got)
	}
	if got := ChildrenOf(TypeDemux); !reflect.DeepEqual(got, []string{TypeASR, TypeVisual}) {
		t.Fatalf("ChildrenOf(DEMUX) = %v", got)
	}
	if got := InputsOf(TypeASR); !reflect.DeepEqual(got, []string{TypeFetch, TypeDemux}) {
		t.Fatalf("InputsOf(ASR) = %v", got)
	}
	if got := InputsOf(TypeVisual); !reflect.DeepEqual(got, []string{TypeFetch, TypeDemux}) {
		t.Fatalf("InputsOf(VISUAL) = %v", got)
	}
	if got := InputsOf(TypeSummary); !reflect.DeepEqual(got, []string{TypeASR, TypeVisual}) {
		t.Fatalf("InputsOf(SUMMARY) = %v", got)
	}
}
