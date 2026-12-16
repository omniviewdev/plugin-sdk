package link_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

// when makes a condition that reads the text at path.
func when(path string, values ...string) *link.KeyCondition {
	return &link.KeyCondition{Path: path, Values: values}
}

// serviceKeys are the keys of a Service of Kubernetes that has a load balancer: the groups its annotation names and
// the host names of its status are the Service's only when it is of type LoadBalancer, and an ExternalName names the
// host that the Service stands for.
func serviceKeys() []link.KeyField {
	balancer := when("spec.type", "LoadBalancer")
	return []link.KeyField{
		{
			Kind:         link.KindAWSVPCID,
			Path:         `metadata.annotations.service\.beta\.kubernetes\.io/aws-load-balancer-security-groups`,
			Split:        ",",
			Relationship: "uses",
			When:         balancer,
		},
		{
			Kind: link.KindAWSELBDNS, Path: "status.loadBalancer.ingress.#.hostname", Relationship: "exposes",
			When: balancer,
		},
		{
			Kind: link.KindDNSName, Path: "spec.externalName", Relationship: "exposes",
			When: when("spec.type", "ExternalName"),
		},
	}
}

const staleGroups = `"metadata": {"annotations": {"service.beta.kubernetes.io/aws-load-balancer-security-groups": ` +
	`"sg-0123456789abcdef0, SG-0fedcba9876543210, web"}}`

func TestAFieldWithAConditionIsReadOnlyForTheRecordsThatMeetIt(t *testing.T) {
	groupA := link.Key{Kind: link.KindAWSVPCID, Value: "sg-0123456789abcdef0", Relationship: "uses"}
	host := link.Key{
		Kind: link.KindAWSELBDNS, Value: "web-1234567890.us-west-2.elb.amazonaws.com", Relationship: "exposes",
	}
	unresolved := func(kind string, count int) []link.Drop {
		drops := make([]link.Drop, count)
		for i := range drops {
			drops[i] = link.Drop{Kind: kind, Reason: link.DropUnresolved}
		}
		return drops
	}
	status := `, "status": {"loadBalancer": {"ingress": [{"hostname": "web-1234567890.us-west-2.elb.amazonaws.com"}]}}`

	for _, tc := range []struct {
		name  string
		body  string
		keys  []link.Key
		drops []link.Drop
	}{
		{
			"a Service of type LoadBalancer", `{` + staleGroups + `, "spec": {"type": "LoadBalancer"}` + status + `}`,
			[]link.Key{groupA, host}, unresolved(link.KindAWSVPCID, 2),
		},
		{
			"a ClusterIP Service that keeps the annotations of its past, and the status",
			`{` + staleGroups + `, "spec": {"type": "ClusterIP"}` + status + `}`, nil, nil,
		},
		{"a Service with no type", `{` + staleGroups + status + `}`, nil, nil},
		{
			"an ExternalName Service, which holds the name and refers to it",
			`{` + staleGroups + `, "spec": {"type": "ExternalName", "externalName": "db.example.org"}}`,
			[]link.Key{{Kind: link.KindDNSName, Value: "db.example.org", Relationship: "exposes"}}, nil,
		},
		{
			"an ExternalName that is no host name is counted",
			`{"spec": {"type": "ExternalName", "externalName": "not a name"}}`, nil, unresolved(link.KindDNSName, 1),
		},
		{
			"a type that is spelled in another case is another type",
			`{` + staleGroups + `, "spec": {"type": "loadbalancer"}` + status + `}`, nil, nil,
		},
		{
			"a type that is longer than the one the condition names",
			`{` + staleGroups + `, "spec": {"type": "LoadBalancerClass"}` + status + `}`, nil, nil,
		},
	} {
		var drops []link.Drop
		keys := extractor(t, serviceKeys()).Extract([]byte(tc.body), nil, func(d link.Drop) { drops = append(drops, d) })
		assert.Equal(t, tc.keys, keys, tc.name)
		assert.Equal(t, tc.drops, drops, tc.name)
	}
}

// A condition meets only a text. A path that reads another thing, or nothing, is not met, and the field it guards is
// not read: nothing is a key and nothing is counted, whatever the field would have said.
func TestAConditionThatReadsNoTextIsNotMetAndItsFieldDropsNothing(t *testing.T) {
	fields := []link.KeyField{{
		Kind: link.KindAWSELBDNS, Path: "status.hosts", Relationship: "exposes", When: when("spec.type", "LoadBalancer"),
	}}
	hosts := `"status": {"hosts": ["not a host", 7, {"a": 1}]}`
	for name, spec := range map[string]string{
		"absent":         `"spec": {}`,
		"no spec":        ``,
		"null":           `"spec": {"type": null}`,
		"a number":       `"spec": {"type": 7}`,
		"a flag":         `"spec": {"type": true}`,
		"an object":      `"spec": {"type": {"LoadBalancer": "LoadBalancer"}}`,
		"a list":         `"spec": {"type": ["LoadBalancer"]}`,
		"an empty text":  `"spec": {"type": ""}`,
		"another member": `"spec": {"kind": "LoadBalancer"}`,
	} {
		body := `{` + hosts
		if spec != "" {
			body += `, ` + spec
		}
		body += `}`
		drops := 0
		keys := extractor(t, fields).Extract([]byte(body), nil, func(link.Drop) { drops++ })
		assert.Empty(t, keys, name)
		assert.Zero(t, drops, "%s: a field that is not read counts nothing", name)
	}

	met := `{` + hosts + `, "spec": {"type": "LoadBalancer"}}`
	drops := 0
	keys := extractor(t, fields).Extract([]byte(met), nil, func(link.Drop) { drops++ })
	assert.Empty(t, keys)
	assert.Equal(t, 3, drops, "the same field of a record that meets the condition is read, and its values counted")
}

func TestAConditionIsMetByOneOfItsValuesOrByTheTextThatBeginsWithOne(t *testing.T) {
	read := func(condition *link.KeyCondition, text string) bool {
		fields := []link.KeyField{{Kind: link.KindAWSARN, Path: "arn", When: condition}}
		body := `{"arn": "arn:aws:s3:::bucket", "kind": "` + text + `"}`
		return len(extractor(t, fields).Extract([]byte(body), nil, nil)) == 1
	}
	exact := when("kind", "alpha", "beta")
	prefix := &link.KeyCondition{Path: "kind", Values: []string{"alpha", "beta"}, Prefix: true}
	for _, tc := range []struct {
		text            string
		equal, prefixed bool
	}{
		{"alpha", true, true},
		{"beta", true, true},
		{"alphabet", false, true},
		{"betamax", false, true},
		{"Alpha", false, false},
		{"alph", false, false},
		{"be", false, false},
		{"gamma", false, false},
		{" alpha", false, false},
		{"", false, false},
	} {
		assert.Equal(t, tc.equal, read(exact, tc.text), "equal: %q", tc.text)
		assert.Equal(t, tc.prefixed, read(prefix, tc.text), "begins with: %q", tc.text)
	}
}

// A path is read as a key's is: a member with a dot in its name is escaped, and the number of an element reads it.
func TestAConditionReadsThePathItNames(t *testing.T) {
	fields := []link.KeyField{
		{
			Kind: link.KindAWSARN, Path: "arn", Relationship: "uses",
			When: when(`metadata.annotations.example\.com/kind`, "managed"),
		},
		{Kind: link.KindAWSAccount, Path: "account", When: when("spec.containers.1.name", "sidecar")},
	}
	body := func(kind, first, second string) []byte {
		return []byte(`{"arn": "arn:aws:s3:::bucket", "account": "123456789012",
		  "metadata": {"annotations": {"example.com/kind": "` + kind + `"}},
		  "spec": {"containers": [{"name": "` + first + `"}, {"name": "` + second + `"}]}}`)
	}
	assert.Equal(t, []link.Key{
		{Kind: link.KindAWSARN, Value: "arn:aws:s3:::bucket", Relationship: "uses"},
		{Kind: link.KindAWSAccount, Value: "123456789012"},
	}, extractor(t, fields).Extract(body("managed", "app", "sidecar"), nil, nil))
	assert.Equal(t, []link.Key{{Kind: link.KindAWSAccount, Value: "123456789012"}},
		extractor(t, fields).Extract(body("other", "app", "sidecar"), nil, nil))
	assert.Equal(t, []link.Key{{Kind: link.KindAWSARN, Value: "arn:aws:s3:::bucket", Relationship: "uses"}},
		extractor(t, fields).Extract(body("managed", "sidecar", "app"), nil, nil),
		"the name in the first place of the list is not the one in the second")
}

// volumeKeys are the keys of a PersistentVolume: the handle of a volume of the CSI driver of EBS is a volume, and the
// handle of one of EFS is a file system and, when it names one, an access point. The three fields read one path.
func volumeKeys() []link.KeyField {
	ebs, efs := when("spec.csi.driver", "ebs.csi.aws.com"), when("spec.csi.driver", "efs.csi.aws.com")
	return []link.KeyField{
		{Kind: link.KindAWSEBSVolume, Path: "spec.csi.volumeHandle", Relationship: "backed_by", When: ebs},
		{Kind: link.KindAWSEFSFileSystem, Path: "spec.csi.volumeHandle", Relationship: "backed_by", When: efs},
		{Kind: link.KindAWSEFSAccessPoint, Path: "spec.csi.volumeHandle", Relationship: "backed_by", When: efs},
		{Kind: link.KindAWSEBSVolume, Path: "spec.awsElasticBlockStore.volumeID", Relationship: "backed_by"},
	}
}

func TestAVolumeIsTheVolumeOfTheDriverThatServesIt(t *testing.T) {
	backed := func(kind, value string) link.Key {
		return link.Key{Kind: kind, Value: value, Relationship: "backed_by"}
	}
	csi := func(driver, handle string) string {
		return `{"spec": {"csi": {"driver": "` + driver + `", "volumeHandle": "` + handle + `"}}}`
	}
	volume := backed(link.KindAWSEBSVolume, "vol-0123456789abcdef0")
	fileSystem := backed(link.KindAWSEFSFileSystem, "fs-0123456789abcdef0")
	accessPoint := backed(link.KindAWSEFSAccessPoint, "fsap-0123456789abcdef0")
	noAccessPoint := []link.Drop{{Kind: link.KindAWSEFSAccessPoint, Reason: link.DropUnresolved}}

	for _, tc := range []struct {
		name  string
		body  string
		keys  []link.Key
		drops []link.Drop
	}{
		{"the CSI driver of EBS", csi("ebs.csi.aws.com", "vol-0123456789abcdef0"), []link.Key{volume}, nil},
		{
			"the CSI driver of EFS, with a path and an access point",
			csi("efs.csi.aws.com", "fs-0123456789abcdef0:/data:fsap-0123456789abcdef0"),
			[]link.Key{fileSystem, accessPoint}, nil,
		},
		{
			"the CSI driver of EFS, with an access point and no path",
			csi("efs.csi.aws.com", "fs-0123456789abcdef0::fsap-0123456789abcdef0"),
			[]link.Key{fileSystem, accessPoint}, nil,
		},
		{
			"the CSI driver of EFS, with no access point: the field of the access point counts the handle",
			csi("efs.csi.aws.com", "fs-0123456789abcdef0"), []link.Key{fileSystem}, noAccessPoint,
		},
		{
			"the CSI driver of EFS, with a path and no access point",
			csi("efs.csi.aws.com", "fs-0123456789abcdef0:/data"), []link.Key{fileSystem}, noAccessPoint,
		},
		{
			"the driver of EBS with a handle that is no volume",
			csi("ebs.csi.aws.com", "fs-0123456789abcdef0"), nil,
			[]link.Drop{{Kind: link.KindAWSEBSVolume, Reason: link.DropUnresolved}},
		},
		{"a driver of another cloud", csi("pd.csi.storage.gke.io", "projects/p/zones/z/disks/d"), nil, nil},
		{"a driver whose name begins with a driver's", csi("efs.csi.aws.com.example", "fs-0123456789abcdef0"), nil, nil},
		{"a volume that is no CSI volume", `{"spec": {"nfs": {"server": "nfs.example.org"}}}`, nil, nil},
		{
			"an in-tree volume, with its zone",
			`{"spec": {"awsElasticBlockStore": {"volumeID": "aws://us-east-1a/vol-0123456789abcdef0"}}}`,
			[]link.Key{volume}, nil,
		},
		{
			"an in-tree volume, by its identifier",
			`{"spec": {"awsElasticBlockStore": {"volumeID": "vol-0123456789abcdef0"}}}`, []link.Key{volume}, nil,
		},
		{
			"an in-tree volume in capitals is a name",
			`{"spec": {"awsElasticBlockStore": {"volumeID": "aws://us-east-1a/VOL-0123456789ABCDEF0"}}}`, nil,
			[]link.Drop{{Kind: link.KindAWSEBSVolume, Reason: link.DropUnresolved}},
		},
	} {
		var drops []link.Drop
		keys := extractor(t, volumeKeys()).Extract([]byte(tc.body), nil, func(d link.Drop) { drops = append(drops, d) })
		assert.Equal(t, tc.keys, keys, tc.name)
		assert.Equal(t, tc.drops, drops, tc.name)
	}
}

func TestANodeThatRunsOnAnInstanceOfAWSHoldsItsInstanceAndNoOtherNodeDoes(t *testing.T) {
	fields := []link.KeyField{{
		Kind: link.KindAWSEC2Instance, Path: "spec.providerID", Relationship: "runs_on",
		When: &link.KeyCondition{Path: "spec.providerID", Values: []string{"aws://"}, Prefix: true},
	}}
	instance := []link.Key{{Kind: link.KindAWSEC2Instance, Value: "i-0123456789abcdef0", Relationship: "runs_on"}}
	for _, tc := range []struct {
		name       string
		providerID string
		keys       []link.Key
		drops      []link.Drop
	}{
		{"an instance", `"aws:///us-west-2a/i-0123456789abcdef0"`, instance, nil},
		{"an instance, in the older form", `"aws://us-west-2a/i-0123456789abcdef0"`, instance, nil},
		{"a machine of GCE", `"gce://my-project/us-central1-a/gke-node-1"`, nil, nil},
		{"a machine of Azure", `"azure:///subscriptions/0a1b/resourceGroups/rg/providers/Compute/vm"`, nil, nil},
		{"a node of kind", `"kind://docker/kind/kind-control-plane"`, nil, nil},
		{
			"a node of Fargate, which is no instance, is counted",
			`"aws:///us-west-2a/fargate-ip-192-168-12-34.us-west-2.compute.internal"`, nil,
			[]link.Drop{{Kind: link.KindAWSEC2Instance, Reason: link.DropUnresolved}},
		},
		{"no provider ID", `null`, nil, nil},
		{"a provider ID that is a number", `7`, nil, nil},
	} {
		var drops []link.Drop
		body := `{"spec": {"providerID": ` + tc.providerID + `}}`
		keys := extractor(t, fields).Extract([]byte(body), nil, func(d link.Drop) { drops = append(drops, d) })
		assert.Equal(t, tc.keys, keys, tc.name)
		assert.Equal(t, tc.drops, drops, tc.name)
	}
}

// The extractor holds what it needs of a declaration, so a caller that changes the declaration afterwards, or builds
// two declarations of one condition, changes nothing it reads.
func TestTheExtractorOwnsTheConditionsItWasMadeFrom(t *testing.T) {
	condition := when("spec.type", "LoadBalancer")
	fields := []link.KeyField{{Kind: link.KindAWSELBDNS, Path: "host", When: condition}}
	e := extractor(t, fields)
	condition.Path, condition.Values[0], condition.Prefix = "spec.kind", "ClusterIP", true
	fields[0].When = nil

	host := `"host": "web-1.us-east-1.elb.amazonaws.com"`
	assert.Len(t, e.Extract([]byte(`{"spec": {"type": "LoadBalancer", "kind": "ClusterIP"}, `+host+`}`), nil, nil), 1)
	assert.Empty(t, e.Extract([]byte(`{"spec": {"type": "ClusterIP", "kind": "ClusterIP"}, `+host+`}`), nil, nil))
}

// Fields that share a condition are read for one answer to it, and fields whose conditions differ by path, or by
// values, or that have none, are each read for their own.
func TestFieldsThatShareAConditionAndFieldsThatDoNotAreEachReadByTheirOwn(t *testing.T) {
	fields := []link.KeyField{
		{Kind: link.KindAWSARN, Path: "arns.0", When: when("p", "a")},
		{Kind: link.KindAWSARN, Path: "arns.1"},
		{Kind: link.KindAWSARN, Path: "arns.2", When: when("p", "a")},
		{Kind: link.KindAWSARN, Path: "arns.3", When: when("q", "a")},
		{Kind: link.KindAWSARN, Path: "arns.4", When: when("p", "b")},
		{Kind: link.KindAWSARN, Path: "arns.5", When: when("p", "a")},
	}
	e := extractor(t, fields)
	arn := func(i int) link.Key {
		return link.Key{Kind: link.KindAWSARN, Value: "arn:aws:s3:::b" + string(rune('0'+i))}
	}
	for _, p := range []string{"a", "b", "c", ""} {
		for _, q := range []string{"a", "z"} {
			body := `{"p": "` + p + `", "q": "` + q + `", "arns": ["arn:aws:s3:::b0", "arn:aws:s3:::b1", "arn:aws:s3:::b2", ` +
				`"arn:aws:s3:::b3", "arn:aws:s3:::b4", "arn:aws:s3:::b5"]}`
			met := [...]bool{p == "a", true, p == "a", q == "a", p == "b", p == "a"}
			var want []link.Key
			for i, read := range met {
				if read {
					want = append(want, arn(i))
				}
			}
			assert.Equal(t, want, e.Extract([]byte(body), nil, nil), "p=%q q=%q", p, q)
		}
	}
}

func BenchmarkExtractAServiceWithConditions(b *testing.B) {
	e, err := link.NewExtractor(link.Core(), serviceKeys())
	require.NoError(b, err)
	body := []byte(`{` + staleGroups + `, "spec": {"type": "LoadBalancer"}, "status": {"loadBalancer": {"ingress": ` +
		`[{"hostname": "web-1234567890.us-west-2.elb.amazonaws.com"}]}}}`)
	keys := make([]link.Key, 0, link.MaxKeysPerResource)
	b.ReportAllocs()
	for range b.N {
		keys = e.Extract(body, keys[:0], nil)
	}
}
