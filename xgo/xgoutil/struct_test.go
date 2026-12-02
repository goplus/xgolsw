/*
 * Copyright (c) 2025 The XGo Authors (xgo.dev). All rights reserved.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package xgoutil

import (
	gotypes "go/types"
	"slices"
	"testing"

	"github.com/goplus/gogen"
	"github.com/goplus/xgo/ast"
	"github.com/goplus/xgo/parser"
	"github.com/goplus/xgo/token"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeclaredMemberType(t *testing.T) {
	for _, tt := range []struct {
		name, source string
		want         ast.Expr
	}{
		{"PointerAlias", "type Record = *(struct { Value int })", (*ast.StructType)(nil)},
		{"NamedPointer", "type Record *struct { Value int }", (*ast.StructType)(nil)},
		{"PointerToInterface", "type Reader = *interface { Read() int }", (*ast.StarExpr)(nil)},
		{"DoublePointer", "type Record = **struct { Value int }", (*ast.StarExpr)(nil)},
		{"ParenthesizedInterface", "type Reader = (interface { Read() int })", (*ast.InterfaceType)(nil)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "types.xgo", tt.source, 0)
			require.NoError(t, err)
			require.Len(t, file.Decls, 1)
			decl, ok := file.Decls[0].(*ast.GenDecl)
			require.True(t, ok)
			require.Len(t, decl.Specs, 1)
			spec, ok := decl.Specs[0].(*ast.TypeSpec)
			require.True(t, ok)
			assert.IsType(t, tt.want, DeclaredMemberType(spec))
		})
	}
}

func TestEmbeddedFieldIdent(t *testing.T) {
	for _, tt := range []struct {
		name, source, want string
		offset             int
	}{
		{name: "Named", source: "Value", want: "Value"},
		{name: "Pointer", source: "*Value", want: "Value", offset: 1},
		{name: "Qualified", source: "dep.Value", want: "Value", offset: 4},
		{name: "Indexed", source: "Value[int]", want: "Value"},
		{name: "ParenthesizedIndexedPointer", source: "(*dep.Pair[int, string])", want: "Pair", offset: 6},
		{name: "Unnamed", source: "[]int"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fset := token.NewFileSet()
			expr, err := parser.ParseExprFrom(fset, "fields.xgo", tt.source, 0)
			require.NoError(t, err)
			ident := EmbeddedFieldIdent(expr)
			if tt.want == "" {
				assert.Nil(t, ident)
				return
			}
			require.NotNil(t, ident)
			assert.Equal(t, tt.want, ident.Name)
			assert.Equal(t, tt.offset, fset.Position(ident.Pos()).Offset)
		})
	}
}

func TestIsNamedStructType(t *testing.T) {
	t.Run("NilNamedType", func(t *testing.T) {
		var named *gotypes.Named
		assert.False(t, IsNamedStructType(named))
	})

	t.Run("StructType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{
			gotypes.NewField(token.NoPos, pkg, "field1", gotypes.Typ[gotypes.String], false),
			gotypes.NewField(token.NoPos, pkg, "field2", gotypes.Typ[gotypes.Int], false),
		}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)
		assert.True(t, IsNamedStructType(named))
	})

	t.Run("EmptyStructType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "EmptyStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)
		assert.True(t, IsNamedStructType(named))
	})

	t.Run("InterfaceType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		interfaceType := gotypes.NewInterfaceType([]*gotypes.Func{}, []gotypes.Type{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestInterface", interfaceType)
		named := gotypes.NewNamed(typeName, interfaceType, nil)
		assert.False(t, IsNamedStructType(named))
	})

	t.Run("BasicType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestInt", gotypes.Typ[gotypes.Int])
		named := gotypes.NewNamed(typeName, gotypes.Typ[gotypes.Int], nil)
		assert.False(t, IsNamedStructType(named))
	})

	t.Run("SliceType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		sliceType := gotypes.NewSlice(gotypes.Typ[gotypes.String])
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestSlice", sliceType)
		named := gotypes.NewNamed(typeName, sliceType, nil)
		assert.False(t, IsNamedStructType(named))
	})

	t.Run("PointerType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		pointerType := gotypes.NewPointer(gotypes.Typ[gotypes.Int])
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestPointer", pointerType)
		named := gotypes.NewNamed(typeName, pointerType, nil)
		assert.False(t, IsNamedStructType(named))
	})

	t.Run("FunctionType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		signature := gotypes.NewSignatureType(nil, nil, nil,
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "x", gotypes.Typ[gotypes.Int])),
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "", gotypes.Typ[gotypes.String])),
			false)
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestFunc", signature)
		named := gotypes.NewNamed(typeName, signature, nil)
		assert.False(t, IsNamedStructType(named))
	})
}

func TestStructMembers(t *testing.T) {
	t.Run("StaticValueDoesNotHidePromotedField", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/framework", "framework")
		field := gotypes.NewField(token.NoPos, pkg, "Count", gotypes.Typ[gotypes.Int], false)
		base := gotypes.NewNamed(gotypes.NewTypeName(0, pkg, "Base", nil), gotypes.NewStruct([]*gotypes.Var{field}, nil), nil)
		embedded := gotypes.NewField(0, pkg, "Base", base, true)
		owner := gotypes.NewNamed(gotypes.NewTypeName(0, pkg, "Owner", nil), gotypes.NewStruct([]*gotypes.Var{embedded}, nil), nil)
		value := gotypes.NewVar(0, pkg, "XGos_Owner_Count", gotypes.Typ[gotypes.Int])
		gogen.NewStaticMember(owner, 0, pkg, "Count", value)

		members := slices.Collect(StructMembers(owner, nil))
		require.Len(t, members, 2)
		assert.Same(t, field, members[1].Member)
	})

	t.Run("SelectorBoundary", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/framework", "framework")
		field := gotypes.NewField(token.NoPos, pkg, "Count", gotypes.Typ[gotypes.Int], false)
		inner := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Base", nil), gotypes.NewStruct([]*gotypes.Var{field}, nil), nil)
		app := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "App", nil), gotypes.NewStruct([]*gotypes.Var{
			gotypes.NewField(token.NoPos, pkg, "Base", gotypes.NewPointer(inner), true),
		}, nil), nil)
		outer := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Outer", nil), gotypes.NewStruct([]*gotypes.Var{
			gotypes.NewField(token.NoPos, pkg, "App", app, true),
		}, nil), nil)
		for _, tt := range []struct {
			name     string
			boundary func(*gotypes.Named) bool
			want     *gotypes.Named
		}{
			{name: "OrdinaryEmbedding", want: inner},
			{name: "Boundary", boundary: func(named *gotypes.Named) bool { return named == app }, want: app},
		} {
			t.Run(tt.name, func(t *testing.T) {
				var members []StructMember
				for member := range StructMembers(outer, tt.boundary) {
					members = append(members, member)
				}
				require.Len(t, members, 3)
				assert.Same(t, field, members[2].Member)
				assert.Same(t, tt.want, members[2].Selector)
			})
		}
	})

	t.Run("UnnamedStruct", func(t *testing.T) {
		pkg := gotypes.NewPackage("main", "main")
		field := gotypes.NewField(token.NoPos, pkg, "value", gotypes.Typ[gotypes.Int], false)
		typ := gotypes.NewStruct([]*gotypes.Var{field}, nil)
		var members []StructMember
		for member := range StructMembers(typ, nil) {
			members = append(members, member)
		}
		require.Len(t, members, 1)
		assert.Same(t, field, members[0].Member)
		assert.Nil(t, members[0].Selector)
	})

	t.Run("EmbeddedInterfaceAlias", func(t *testing.T) {
		for _, stopEarly := range []bool{false, true} {
			name := "AllMembers"
			if stopEarly {
				name = "StopAtInterfaceMethod"
			}
			t.Run(name, func(t *testing.T) {
				pkg := gotypes.NewPackage("example.com/framework", "framework")
				first := newTestFunc(pkg, "First", false)
				last := newTestFunc(pkg, "Last", false)
				hidden := newTestFunc(pkg, "hidden", false)
				iface := gotypes.NewInterfaceType([]*gotypes.Func{first, last, hidden}, nil).Complete()
				reader := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Reader", nil), iface, nil)
				alias := gotypes.NewAlias(gotypes.NewTypeName(token.NoPos, pkg, "Alias", nil), reader)
				embedded := gotypes.NewField(token.NoPos, pkg, "Alias", alias, true)
				outer := gotypes.NewStruct([]*gotypes.Var{embedded}, nil)
				var members []StructMember
				for member := range StructMembers(outer, nil) {
					members = append(members, member)
					if stopEarly && member.Member == first {
						break
					}
				}
				want := []StructMember{{Member: embedded}, {Member: first, Selector: reader}}
				if !stopEarly {
					want = append(want, StructMember{Member: last, Selector: reader})
				}
				assert.Equal(t, want, members)
			})
		}
	})

	t.Run("StopAtTransitivelyEmbeddedMethod", func(t *testing.T) {
		pkg := gotypes.NewPackage("example.com/framework", "framework")
		read := newTestFunc(pkg, "Read", false)
		write := newTestFunc(pkg, "Write", false)
		reader := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Reader", nil),
			gotypes.NewInterfaceType([]*gotypes.Func{read, write}, nil).Complete(), nil)
		derived := gotypes.NewNamed(gotypes.NewTypeName(token.NoPos, pkg, "Derived", nil),
			gotypes.NewInterfaceType(nil, []gotypes.Type{reader}).Complete(), nil)
		field := gotypes.NewField(token.NoPos, pkg, "Derived", derived, true)
		outer := gotypes.NewStruct([]*gotypes.Var{field}, nil)

		var members []StructMember
		for member := range StructMembers(outer, nil) {
			members = append(members, member)
			if member.Member == read {
				break
			}
		}
		assert.Equal(t, []StructMember{{Member: field}, {Member: read, Selector: reader}}, members)
	})

	t.Run("NilNamedType", func(t *testing.T) {
		var (
			named  *gotypes.Named
			called bool
		)
		for range StructMembers(named, nil) {
			called = true
		}
		assert.False(t, called)
	})

	t.Run("BasicType", func(t *testing.T) {
		assert.Empty(t, slices.Collect(StructMembers(gotypes.Typ[gotypes.String], nil)))
	})

	t.Run("NonStructType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestInt", gotypes.Typ[gotypes.Int])
		named := gotypes.NewNamed(typeName, gotypes.Typ[gotypes.Int], nil)

		var called bool
		for range StructMembers(named, nil) {
			called = true
		}
		assert.False(t, called)
	})

	t.Run("EmptyStruct", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "EmptyStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		var called bool
		for range StructMembers(named, nil) {
			called = true
		}
		assert.False(t, called)
	})

	t.Run("SimpleStructWithFields", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		field1 := gotypes.NewField(token.NoPos, pkg, "Field1", gotypes.Typ[gotypes.String], false)
		field2 := gotypes.NewField(token.NoPos, pkg, "Field2", gotypes.Typ[gotypes.Int], false)
		structType := gotypes.NewStruct([]*gotypes.Var{field1, field2}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		var (
			members   []gotypes.Object
			selectors []*gotypes.Named
		)
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
			selectors = append(selectors, structMember.Selector)
		}
		require.Len(t, members, 2)
		assert.Equal(t, "Field1", members[0].Name())
		assert.Equal(t, "Field2", members[1].Name())
		assert.Equal(t, named, selectors[0])
		assert.Equal(t, named, selectors[1])
	})

	t.Run("StructWithMethods", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		// Add a method to the named type.
		signature := gotypes.NewSignatureType(nil, nil, nil,
			gotypes.NewTuple(),
			gotypes.NewTuple(gotypes.NewParam(token.NoPos, pkg, "", gotypes.Typ[gotypes.String])),
			false)
		method := gotypes.NewFunc(token.NoPos, pkg, "Method1", signature)
		named.AddMethod(method)

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
		}
		require.Len(t, members, 1)
		assert.Equal(t, "Method1", members[0].Name())
	})

	t.Run("MethodEarlyTermination", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		signature := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		named.AddMethod(gotypes.NewFunc(token.NoPos, pkg, "Method1", signature))
		named.AddMethod(gotypes.NewFunc(token.NoPos, pkg, "Method2", signature))

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
			break
		}

		require.Len(t, members, 1)
		assert.Equal(t, "Method1", members[0].Name())
	})

	t.Run("UnexportedMethodSkipped", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		structType := gotypes.NewStruct([]*gotypes.Var{}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		signature := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		named.AddMethod(gotypes.NewFunc(token.NoPos, pkg, "ExportedMethod", signature))
		named.AddMethod(gotypes.NewFunc(token.NoPos, pkg, "unexportedMethod", signature))

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
		}

		require.Len(t, members, 1)
		assert.Equal(t, "ExportedMethod", members[0].Name())
	})
	t.Run("StructWithEmbeddedStruct", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		// Create embedded struct.
		embeddedField := gotypes.NewField(token.NoPos, pkg, "EmbeddedField", gotypes.Typ[gotypes.String], false)
		embeddedStructType := gotypes.NewStruct([]*gotypes.Var{embeddedField}, []string{})
		embeddedTypeName := gotypes.NewTypeName(token.NoPos, pkg, "EmbeddedStruct", embeddedStructType)
		embeddedNamed := gotypes.NewNamed(embeddedTypeName, embeddedStructType, nil)

		// Create main struct with embedded field.
		mainField := gotypes.NewField(token.NoPos, pkg, "MainField", gotypes.Typ[gotypes.Int], false)
		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "EmbeddedStruct", embeddedNamed, true) // embedded
		mainStructType := gotypes.NewStruct([]*gotypes.Var{mainField, embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember.Member)
		}
		require.Len(t, members, 3)
		memberNames := make([]string, len(members))
		for i, member := range members {
			memberNames[i] = member.Name()
		}
		assert.Contains(t, memberNames, "MainField")
		assert.Contains(t, memberNames, "EmbeddedStruct")
		assert.Contains(t, memberNames, "EmbeddedField")
	})

	t.Run("EarlyTermination", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		field1 := gotypes.NewField(token.NoPos, pkg, "Field1", gotypes.Typ[gotypes.String], false)
		field2 := gotypes.NewField(token.NoPos, pkg, "Field2", gotypes.Typ[gotypes.Int], false)
		structType := gotypes.NewStruct([]*gotypes.Var{field1, field2}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
			break
		}
		require.Len(t, members, 1)
		assert.Equal(t, "Field1", members[0].Name())
	})

	t.Run("CircularReferenceAvoidance", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		// Create type names first.
		typeNameA := gotypes.NewTypeName(token.NoPos, pkg, "StructA", nil)
		typeNameB := gotypes.NewTypeName(token.NoPos, pkg, "StructB", nil)

		// Create placeholder named types.
		namedA := gotypes.NewNamed(typeNameA, nil, nil)
		namedB := gotypes.NewNamed(typeNameB, nil, nil)

		// Create fields that reference each other.
		fieldAToB := gotypes.NewField(token.NoPos, pkg, "StructB", namedB, true)
		fieldBToA := gotypes.NewField(token.NoPos, pkg, "StructA", namedA, true)

		// Create struct types with circular references.
		structATypeWithB := gotypes.NewStruct([]*gotypes.Var{fieldAToB}, []string{})
		structBTypeWithA := gotypes.NewStruct([]*gotypes.Var{fieldBToA}, []string{})

		// Set the underlying types.
		namedA.SetUnderlying(structATypeWithB)
		namedB.SetUnderlying(structBTypeWithA)

		var callCount int
		for range StructMembers(namedA, nil) {
			callCount++
		}
		assert.GreaterOrEqual(t, callCount, 0) // Should not cause infinite recursion.
	})

	t.Run("UnexportedFieldsAndMethods", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		exportedField := gotypes.NewField(token.NoPos, pkg, "ExportedField", gotypes.Typ[gotypes.String], false)
		unexportedField := gotypes.NewField(token.NoPos, pkg, "unexportedField", gotypes.Typ[gotypes.Int], false)
		structType := gotypes.NewStruct([]*gotypes.Var{exportedField, unexportedField}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
		}

		// Only exported field should be included.
		require.Len(t, members, 1)
		assert.Equal(t, "ExportedField", members[0].Name())
	})
	t.Run("DuplicateMemberNames", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		// Create embedded struct with a field.
		embeddedField := gotypes.NewField(token.NoPos, pkg, "SameName", gotypes.Typ[gotypes.String], false)
		embeddedStructType := gotypes.NewStruct([]*gotypes.Var{embeddedField}, []string{})
		embeddedTypeName := gotypes.NewTypeName(token.NoPos, pkg, "EmbeddedStruct", embeddedStructType)
		embeddedNamed := gotypes.NewNamed(embeddedTypeName, embeddedStructType, nil)

		// Create main struct with same field name.
		mainField := gotypes.NewField(token.NoPos, pkg, "SameName", gotypes.Typ[gotypes.Int], false)
		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "EmbeddedStruct", embeddedNamed, true)
		mainStructType := gotypes.NewStruct([]*gotypes.Var{mainField, embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember.Member)
		}

		// Should see SameName (first occurrence) and EmbeddedStruct, but not the duplicate SameName.
		require.Len(t, members, 2)
		memberNames := make([]string, len(members))
		memberTypes := make([]gotypes.Type, len(members))
		for i, member := range members {
			memberNames[i] = member.Name()
			memberTypes[i] = member.Type()
		}
		assert.Contains(t, memberNames, "SameName")
		assert.Contains(t, memberNames, "EmbeddedStruct")
		// First occurrence should be from main struct (Int type).
		sameNameIndex := -1
		for i, name := range memberNames {
			if name == "SameName" {
				sameNameIndex = i
				break
			}
		}
		assert.NotEqual(t, -1, sameNameIndex)
		assert.Equal(t, gotypes.Typ[gotypes.Int], memberTypes[sameNameIndex])
	})

	t.Run("FieldAndMethodWithSameName", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")
		field := gotypes.NewField(token.NoPos, pkg, "SameName", gotypes.Typ[gotypes.Int], false)
		structType := gotypes.NewStruct([]*gotypes.Var{field}, []string{})
		typeName := gotypes.NewTypeName(token.NoPos, pkg, "TestStruct", structType)
		named := gotypes.NewNamed(typeName, structType, nil)

		signature := gotypes.NewSignatureType(nil, nil, nil, nil, nil, false)
		named.AddMethod(gotypes.NewFunc(token.NoPos, pkg, "SameName", signature))

		var members []gotypes.Object
		for structMember := range StructMembers(named, nil) {
			members = append(members, structMember.Member)
		}

		require.Len(t, members, 1)
		assert.Equal(t, "SameName", members[0].Name())
		assert.Equal(t, gotypes.Typ[gotypes.Int], members[0].Type())
	})

	t.Run("EmbeddedPointerStruct", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		// Create embedded struct.
		embeddedField := gotypes.NewField(token.NoPos, pkg, "EmbeddedField", gotypes.Typ[gotypes.String], false)
		embeddedStructType := gotypes.NewStruct([]*gotypes.Var{embeddedField}, []string{})
		embeddedTypeName := gotypes.NewTypeName(token.NoPos, pkg, "EmbeddedStruct", embeddedStructType)
		embeddedNamed := gotypes.NewNamed(embeddedTypeName, embeddedStructType, nil)

		// Create main struct with embedded pointer field.
		mainField := gotypes.NewField(token.NoPos, pkg, "MainField", gotypes.Typ[gotypes.Int], false)
		embeddedPointerType := gotypes.NewPointer(embeddedNamed)
		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "EmbeddedStruct", embeddedPointerType, true)
		mainStructType := gotypes.NewStruct([]*gotypes.Var{mainField, embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember.Member)
		}
		require.Len(t, members, 3)
		memberNames := make([]string, len(members))
		for i, member := range members {
			memberNames[i] = member.Name()
		}
		assert.Contains(t, memberNames, "MainField")
		assert.Contains(t, memberNames, "EmbeddedStruct")
		assert.Contains(t, memberNames, "EmbeddedField")
	})

	t.Run("SelectorStopsAtUnexportedEmbeddedType", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		innerField := gotypes.NewField(token.NoPos, pkg, "ExportedField", gotypes.Typ[gotypes.String], false)
		innerStructType := gotypes.NewStruct([]*gotypes.Var{innerField}, []string{})
		innerTypeName := gotypes.NewTypeName(token.NoPos, pkg, "embeddedStruct", innerStructType)
		innerNamed := gotypes.NewNamed(innerTypeName, innerStructType, nil)

		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "embeddedStruct", innerNamed, true)
		mainStructType := gotypes.NewStruct([]*gotypes.Var{embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []StructMember
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember)
		}

		require.Len(t, members, 1)
		assert.Equal(t, "ExportedField", members[0].Member.Name())
		assert.Equal(t, mainNamed, members[0].Selector)
	})

	t.Run("EmbeddedNamedNonStructWithoutMethods", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		namedInt := gotypes.NewNamed(
			gotypes.NewTypeName(token.NoPos, pkg, "EmbeddedInt", gotypes.Typ[gotypes.Int]),
			gotypes.Typ[gotypes.Int],
			nil,
		)
		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "EmbeddedInt", namedInt, true)
		mainStructType := gotypes.NewStruct([]*gotypes.Var{embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []gotypes.Object
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember.Member)
		}

		require.Len(t, members, 1)
		assert.Equal(t, "EmbeddedInt", members[0].Name())
	})

	t.Run("EmbeddedEarlyTermination", func(t *testing.T) {
		pkg := gotypes.NewPackage("test", "test")

		embeddedField := gotypes.NewField(token.NoPos, pkg, "EmbeddedField", gotypes.Typ[gotypes.String], false)
		embeddedStructType := gotypes.NewStruct([]*gotypes.Var{embeddedField}, []string{})
		embeddedTypeName := gotypes.NewTypeName(token.NoPos, pkg, "EmbeddedStruct", embeddedStructType)
		embeddedNamed := gotypes.NewNamed(embeddedTypeName, embeddedStructType, nil)

		mainField := gotypes.NewField(token.NoPos, pkg, "MainField", gotypes.Typ[gotypes.Int], false)
		embeddedFieldVar := gotypes.NewField(token.NoPos, pkg, "EmbeddedStruct", embeddedNamed, true)
		mainStructType := gotypes.NewStruct([]*gotypes.Var{mainField, embeddedFieldVar}, []string{})
		mainTypeName := gotypes.NewTypeName(token.NoPos, pkg, "MainStruct", mainStructType)
		mainNamed := gotypes.NewNamed(mainTypeName, mainStructType, nil)

		var members []string
		for structMember := range StructMembers(mainNamed, nil) {
			members = append(members, structMember.Member.Name())
			if structMember.Member.Name() == "EmbeddedField" {
				break
			}
		}

		assert.Equal(t, []string{"MainField", "EmbeddedStruct", "EmbeddedField"}, members)
	})
}
