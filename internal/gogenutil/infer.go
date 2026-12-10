package gogenutil

import (
	"errors"
	gotypes "go/types"
	"runtime"
	"slices"
	"strings"

	"github.com/goplus/gogen"
)

// InferFunc infers a signature with Gogen and reports a multi-value
// inference panic as an error.
func InferFunc(pkg *gogen.Package, fn *gogen.Element, sig *gotypes.Signature, typeArgs []gotypes.Type,
	operands []*gogen.Element, flags gogen.InstrFlags,
) (_ gotypes.Type, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if !IsTupleInferencePanic(recovered, operands) {
				panic(recovered)
			}
			err = errors.New("cannot infer type arguments from a multi-valued operand")
		}
	}()
	return gogen.InferFunc(pkg, fn, sig, typeArgs, operands, flags)
}

// IsTupleInferencePanic reports a panic caused by Go inference binding a
// type parameter to a multi-value operand. Go can replace the original panic
// with an assertion failure before unwinding the inference stack.
func IsTupleInferencePanic(recovered any, operands []*gogen.Element) bool {
	message, ok := recovered.(string)
	if !ok || message != "unexpected *types.Tuple" && !strings.HasSuffix(message, ": assertion failed") {
		return false
	}
	if !slices.ContainsFunc(operands, func(operand *gogen.Element) bool {
		_, tuple := operand.Type.(*gotypes.Tuple)
		return tuple
	}) {
		return false
	}
	var stack [16]uintptr
	pcs := stack[:]
	for {
		n := runtime.Callers(2, pcs)
		frames := runtime.CallersFrames(pcs[:n])
		for {
			frame, more := frames.Next()
			if frame.Function == "go/types.(*cycleFinder).typ" {
				return true
			}
			if !more {
				break
			}
		}
		if n < len(pcs) {
			return false
		}
		pcs = make([]uintptr, 2*len(pcs))
	}
}
