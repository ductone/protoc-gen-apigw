package apigw

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	apigw_v1 "github.com/ductone/protoc-gen-apigw/apigw/v1"
	"github.com/ductone/protoc-gen-apigw/tfoverlay"
)

// The generator reads proto comments through protoc-gen-star's SourceCodeInfo,
// which is present in a real CodeGeneratorRequest but absent from the
// descriptors compiled into Go packages. The tests therefore drive the plugin
// from a committed descriptor set that carries source info for the two example
// files under test.
//
// Regenerate after editing either example proto:
//
//	make testdata
const (
	descriptorFixturePath = "testdata/example.fds.bin"
	descriptorFixtureDir  = "testdata"
)

var fixtureTargets = []string{
	"bookstore/v1/bookstore.proto",
	"tfcustomize/v1/tfcustomize.proto",
}

var updateDescriptorFixture = flag.Bool(
	"update-descriptors", false,
	"regenerate "+descriptorFixturePath+" from the example protos with buf")

// TestRegenerateDescriptorFixture rewrites the fixture. It is skipped unless
// -update-descriptors is passed, so it never depends on buf during a normal
// test run.
func TestRegenerateDescriptorFixture(t *testing.T) {
	if !*updateDescriptorFixture {
		t.Skip("pass -update-descriptors to regenerate " + descriptorFixturePath)
	}
	set := &descriptorpb.FileDescriptorSet{}
	for _, target := range fixtureTargets {
		built, err := buildFileDescriptorSet(t, filepath.Dir("example/"+target))
		if err != nil {
			t.Fatalf("buf build for %s: %v", target, err)
		}
		found := false
		for _, f := range built.GetFile() {
			if f.GetName() != target {
				continue
			}
			found = true
			set.File = append(set.File, f)
		}
		if !found {
			t.Fatalf("buf build did not produce %s", target)
		}
	}
	data, err := proto.Marshal(set)
	if err != nil {
		t.Fatalf("marshaling fixture: %v", err)
	}
	if err := os.MkdirAll(descriptorFixtureDir, 0o750); err != nil {
		t.Fatalf("creating %s: %v", descriptorFixtureDir, err)
	}
	if err := os.WriteFile(descriptorFixturePath, data, 0o600); err != nil {
		t.Fatalf("writing %s: %v", descriptorFixturePath, err)
	}
	t.Logf("wrote %s (%d bytes, %d files)", descriptorFixturePath, len(data), len(set.GetFile()))
}

func buildFileDescriptorSet(t *testing.T, path string) (*descriptorpb.FileDescriptorSet, error) {
	t.Helper()
	cmd := exec.Command("buf", "build", "--as-file-descriptor-set", "--path", path, "-o", "-")
	// buf resolves the workspace from its working directory, and the tests run
	// inside internal/apigw.
	cmd.Dir = filepath.Join("..", "..")
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("running buf: %w", err)
	}
	set := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(out, set); err != nil {
		return nil, fmt.Errorf("decoding buf output: %w", err)
	}
	return set, nil
}

func loadDescriptorFixture(t *testing.T) map[string]*descriptorpb.FileDescriptorProto {
	t.Helper()
	data, err := os.ReadFile(descriptorFixturePath)
	if err != nil {
		t.Fatalf("reading %s: %v (run `make testdata`)", descriptorFixturePath, err)
	}
	set := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(data, set); err != nil {
		t.Fatalf("decoding %s: %v", descriptorFixturePath, err)
	}
	files := map[string]*descriptorpb.FileDescriptorProto{}
	for _, f := range set.GetFile() {
		files[f.GetName()] = f
	}
	for _, target := range fixtureTargets {
		if _, ok := files[target]; !ok {
			t.Fatalf("%s does not contain %s (run `make testdata`)", descriptorFixturePath, target)
		}
	}
	return files
}

// TestDescriptorFixtureIsCurrent catches a proto edited without regenerating
// the fixture: the fixture must describe exactly the same file, ignoring the
// source info the Go registry does not carry.
func TestDescriptorFixtureIsCurrent(t *testing.T) {
	files := loadDescriptorFixture(t)
	for _, target := range fixtureTargets {
		t.Run(target, func(t *testing.T) {
			registered, err := protoregistry.GlobalFiles.FindFileByPath(target)
			if err != nil {
				t.Fatalf("finding %s in the global registry: %v", target, err)
			}
			want := protodesc.ToFileDescriptorProto(registered)
			got := proto.Clone(files[target]).(*descriptorpb.FileDescriptorProto)
			got.SourceCodeInfo = nil
			if !proto.Equal(want, got) {
				t.Fatalf("%s is stale (the proto changed): run `make testdata`", descriptorFixturePath)
			}
			if len(files[target].GetSourceCodeInfo().GetLocation()) == 0 {
				t.Fatalf("%s has no source info; the fixture cannot drive the generator", target)
			}
		})
	}
}

func TestCrossFileFieldCustomization(t *testing.T) {
	const modelsProto = "models.proto"
	const serviceProto = "service.proto"

	fieldOptions := &descriptorpb.FieldOptions{}
	proto.SetExtension(fieldOptions, apigw_v1.E_Field, &apigw_v1.FieldOptions{
		FieldOptions: []*apigw_v1.FieldOption{{
			Customizations: []*apigw_v1.OpenAPICustomization{{
				Key: "x-speakeasy-param-computed", ValueJson: "false",
			}},
		}},
	})

	service := func(name, route string) *descriptorpb.ServiceDescriptorProto {
		methodOptions := &descriptorpb.MethodOptions{}
		proto.SetExtension(methodOptions, apigw_v1.E_Method, &apigw_v1.MethodOptions{
			Operations: []*apigw_v1.Operation{{Method: "GET", Route: route}},
		})
		return &descriptorpb.ServiceDescriptorProto{
			Name: proto.String(name),
			Method: []*descriptorpb.MethodDescriptorProto{{
				Name: proto.String("Get"), InputType: proto.String(".crossfile.Request"),
				OutputType: proto.String(".crossfile.Thing"), Options: methodOptions,
			}},
		}
	}

	// Source locations are needed for comments the generator reads on methods,
	// messages, and fields.
	sourceInfo := func(paths ...[]int32) *descriptorpb.SourceCodeInfo {
		info := &descriptorpb.SourceCodeInfo{}
		for _, path := range paths {
			info.Location = append(info.Location, &descriptorpb.SourceCodeInfo_Location{Path: path})
		}
		return info
	}

	models := &descriptorpb.FileDescriptorProto{
		Name: proto.String(modelsProto), Package: proto.String("crossfile"), Syntax: proto.String("proto3"),
		Options:    &descriptorpb.FileOptions{GoPackage: proto.String("example.com/crossfile")},
		Dependency: []string{"apigw/v1/apigw.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{Name: proto.String("Request")},
			{Name: proto.String("Thing"), Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String("status"), Number: proto.Int32(1),
				Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(), Options: fieldOptions,
			}}},
		},
		Service:        []*descriptorpb.ServiceDescriptorProto{service("LocalService", "/local")},
		SourceCodeInfo: sourceInfo([]int32{4, 0}, []int32{4, 1}, []int32{4, 1, 2, 0}, []int32{6, 0, 2, 0}),
	}
	consumer := &descriptorpb.FileDescriptorProto{
		Name: proto.String(serviceProto), Package: proto.String("crossfile"), Syntax: proto.String("proto3"),
		Options:        &descriptorpb.FileOptions{GoPackage: proto.String("example.com/crossfile")},
		Dependency:     []string{modelsProto, "apigw/v1/apigw.proto"},
		Service:        []*descriptorpb.ServiceDescriptorProto{service("ImportingService", "/importing")},
		SourceCodeInfo: sourceInfo([]int32{6, 0, 2, 0}),
	}
	for _, tc := range []struct {
		name          string
		targets       []string
		overlays      []string
		configureFile func(*descriptorpb.FileDescriptorProto)
	}{
		{
			name:     "both files generate overlays",
			targets:  []string{modelsProto, serviceProto},
			overlays: []string{"local_service", "importing_service"},
		},
		{
			name:     "only the importing target emits the schema",
			targets:  []string{modelsProto, serviceProto},
			overlays: []string{"importing_service"},
			configureFile: func(file *descriptorpb.FileDescriptorProto) {
				file.Service = nil
				file.SourceCodeInfo = sourceInfo([]int32{4, 0}, []int32{4, 1}, []int32{4, 1, 2, 0})
			},
		},
		{
			name:     "only the importing file is a target",
			targets:  []string{serviceProto},
			overlays: []string{"importing_service"},
			configureFile: func(file *descriptorpb.FileDescriptorProto) {
				unused := proto.Clone(file.MessageType[1]).(*descriptorpb.DescriptorProto)
				unused.Name = proto.String("Unused")
				file.MessageType = append(file.MessageType, unused)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declaringFile := proto.Clone(models).(*descriptorpb.FileDescriptorProto)
			if tc.configureFile != nil {
				tc.configureFile(declaringFile)
			}
			fixtures := map[string]*descriptorpb.FileDescriptorProto{modelsProto: declaringFile, serviceProto: consumer}
			artifacts, err := renderArtifacts(fixtures, tc.targets...)
			if err != nil {
				t.Fatalf("generating fixtures: %v", err)
			}
			for _, name := range tc.overlays {
				_, raw := artifactEndingWith(t, artifacts, "."+name+"."+tfoverlay.ArtifactSuffix)
				overlay, err := tfoverlay.Parse([]byte(raw))
				if err != nil {
					t.Fatalf("parsing %s overlay: %v", name, err)
				}
				if len(overlay.Operations) != 1 {
					t.Fatalf("%s emitted %d operations, want 1", name, len(overlay.Operations))
				}
				op := overlay.Operations[0]
				if op.Pointer != "/components/schemas/crossfile.Thing/properties/status" ||
					op.Key != "x-speakeasy-param-computed" || op.Mode != tfoverlay.ModeSet || op.Value == nil ||
					op.Value.Tag != "!!bool" || op.Value.Value != "false" {
					t.Fatalf("%s emitted unexpected operation: %s", name, raw)
				}
				_, spec := artifactEndingWith(t, artifacts, "."+name+".oas31.yaml")
				if strings.Contains(spec, op.Key) {
					t.Fatalf("%s published spec contains Terraform-only %s", name, op.Key)
				}
			}
		})
	}
}
