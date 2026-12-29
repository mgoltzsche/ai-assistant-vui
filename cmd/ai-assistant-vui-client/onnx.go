package main

import (
	"fmt"
	"os"

	"google.golang.org/protobuf/encoding/protowire"
)

// onnxTensorInfo is a model input or output: its name and shape, with
// dynamic (symbolic) dimensions reported as -1.
type onnxTensorInfo struct {
	name string
	dims []int64
}

// inspectONNX reads the graph inputs (excluding initializers) and outputs of
// an ONNX model file without requiring the ONNX Runtime to be loaded, so the
// sessions can be created with the correct tensor names and the wake word
// models can derive their feature frame count from the input shape.
//
// It parses the protobuf wire format directly (see the ONNX ModelProto:
// graph=7, graph.input=11, graph.output=12, graph.initializer=5,
// ValueInfoProto.name=1, ValueInfoProto.type=2, TensorProto.name=8).
func inspectONNX(path string) (inputs, outputs []onnxTensorInfo, err error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read model: %w", err)
	}

	var graph []byte
	if err := rangeProtoFields(data, func(num protowire.Number, typ protowire.Type, val []byte) bool {
		if num == 7 && typ == protowire.BytesType { // ModelProto.graph
			graph = val
			return false
		}
		return true
	}); err != nil {
		return nil, nil, fmt.Errorf("parse model %s: %w", path, err)
	}
	if graph == nil {
		return nil, nil, fmt.Errorf("parse model %s: no graph found", path)
	}

	initializers := map[string]bool{}
	var graphInputs, graphOutputs []onnxTensorInfo
	if err := rangeProtoFields(graph, func(num protowire.Number, typ protowire.Type, val []byte) bool {
		if typ != protowire.BytesType {
			return true
		}
		switch num {
		case 5: // GraphProto.initializer (TensorProto)
			if name, ok := protoString(val, 8); ok {
				initializers[name] = true
			}
		case 11: // GraphProto.input (ValueInfoProto)
			if info, ok := parseValueInfo(val); ok {
				graphInputs = append(graphInputs, info)
			}
		case 12: // GraphProto.output (ValueInfoProto)
			if info, ok := parseValueInfo(val); ok {
				graphOutputs = append(graphOutputs, info)
			}
		}
		return true
	}); err != nil {
		return nil, nil, fmt.Errorf("parse graph of model %s: %w", path, err)
	}

	for _, input := range graphInputs {
		if !initializers[input.name] {
			inputs = append(inputs, input)
		}
	}

	if len(inputs) == 0 || len(graphOutputs) == 0 {
		return nil, nil, fmt.Errorf("parse model %s: found %d inputs and %d outputs", path, len(inputs), len(graphOutputs))
	}

	return inputs, graphOutputs, nil
}

// parseValueInfo extracts the name and tensor shape from a ValueInfoProto.
func parseValueInfo(val []byte) (onnxTensorInfo, bool) {
	info := onnxTensorInfo{}
	var typeProto []byte
	if err := rangeProtoFields(val, func(num protowire.Number, typ protowire.Type, v []byte) bool {
		if typ != protowire.BytesType {
			return true
		}
		switch num {
		case 1: // ValueInfoProto.name
			info.name = string(v)
		case 2: // ValueInfoProto.type (TypeProto)
			typeProto = v
		}
		return true
	}); err != nil || info.name == "" {
		return info, false
	}

	var shapeProto []byte
	if typeProto != nil {
		var tensorType []byte
		_ = rangeProtoFields(typeProto, func(num protowire.Number, typ protowire.Type, v []byte) bool {
			if num == 2 && typ == protowire.BytesType { // TypeProto.tensor (TypeProto.Tensor)
				tensorType = v
				return false
			}
			return true
		})
		if tensorType != nil {
			_ = rangeProtoFields(tensorType, func(num protowire.Number, typ protowire.Type, v []byte) bool {
				if num == 2 && typ == protowire.BytesType { // TypeProto.Tensor.shape (TensorShapeProto)
					shapeProto = v
					return false
				}
				return true
			})
		}
	}

	if shapeProto != nil {
		_ = rangeProtoFields(shapeProto, func(num protowire.Number, typ protowire.Type, v []byte) bool {
			if num != 1 || typ != protowire.BytesType { // TensorShapeProto.dim
				return true
			}
			dim := int64(-1)
			_ = rangeProtoFields(v, func(num protowire.Number, typ protowire.Type, v []byte) bool {
				if num == 1 && typ == protowire.VarintType { // Dimension.dim_value
					if value, n := protowire.ConsumeVarint(v); n >= 0 && value > 0 {
						dim = int64(value)
					}
				}
				return true
			})
			info.dims = append(info.dims, dim)
			return true
		})
	}

	return info, true
}

// rangeProtoFields iterates over the fields of a protobuf message, passing
// the raw value bytes of each field to fn.
func rangeProtoFields(buf []byte, fn func(num protowire.Number, typ protowire.Type, val []byte) bool) error {
	for len(buf) > 0 {
		num, typ, pos := protowire.ConsumeTag(buf)
		if num < 0 {
			return fmt.Errorf("invalid field tag")
		}
		buf = buf[pos:]

		var val []byte
		var n int
		if typ == protowire.BytesType {
			val, n = protowire.ConsumeBytes(buf)
		} else {
			n = protowire.ConsumeFieldValue(num, typ, buf)
			if n >= 0 {
				val = buf[:n]
			}
		}
		if n < 0 {
			return fmt.Errorf("invalid value for field %d", num)
		}
		buf = buf[n:]

		if !fn(num, typ, val) {
			return nil
		}
	}

	return nil
}

func protoString(val []byte, field protowire.Number) (string, bool) {
	var name string
	found := false
	_ = rangeProtoFields(val, func(num protowire.Number, typ protowire.Type, v []byte) bool {
		if num == field && typ == protowire.BytesType {
			name = string(v)
			found = true
			return false
		}
		return true
	})
	return name, found
}
