package link_test

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

const (
	digestHex  = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	digestText = "sha256:" + digestHex
)

// row is one value of a kind and what the kind writes it as; an empty want says that the kind refuses it.
type row struct {
	in, want string
}

const (
	cephFSIDA = "0123abcd-0123-4abc-8def-0123456789ab"
	cephFSIDB = "fedcba98-7654-4321-8def-0123456789ab"
	nilUUID   = "00000000-0000-0000-0000-000000000000"
	maxUUID   = "ffffffff-ffff-ffff-ffff-ffffffffffff"
)

func spkiRaw() []byte {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i)
	}
	return raw
}

func normalizerRows() map[string][]row {
	spki := hex.EncodeToString(spkiRaw())
	var pairs []string
	for i := 0; i < len(spki); i += 2 {
		pairs = append(pairs, strings.ToUpper(spki[i:i+2]))
	}
	colons := strings.Join(pairs, ":")
	return map[string][]row{
		link.KindAWSARN: {
			{
				"arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/web/50dc6c495c0c9188",
				"arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/web/50dc6c495c0c9188",
			},
			{
				"arn:aws:ELASTICLOADBALANCING:US-EAST-1:123456789012:loadbalancer/app/Web/50dc",
				"arn:aws:elasticloadbalancing:us-east-1:123456789012:loadbalancer/app/Web/50dc",
			},
			{
				"  arn:aws:acm:eu-west-1:123456789012:certificate/abc-123\n",
				"arn:aws:acm:eu-west-1:123456789012:certificate/abc-123",
			},
			{"arn:aws:s3:::my-bucket", "arn:aws:s3:::my-bucket"},
			{"arn:aws:iam::aws:policy/AdministratorAccess", "arn:aws:iam::aws:policy/AdministratorAccess"},
			{
				"arn:aws-cn:ec2:cn-north-1:123456789012:instance/i-0123456789abcdef0",
				"arn:aws-cn:ec2:cn-north-1:123456789012:instance/i-0123456789abcdef0",
			},
			{
				"arn:aws-us-gov:ec2:us-gov-west-1:123456789012:instance/i-0123456789abcdef0",
				"arn:aws-us-gov:ec2:us-gov-west-1:123456789012:instance/i-0123456789abcdef0",
			},
			{"", ""},
			{"arn:aws:ec2", ""},
			{"arn:aws:ec2:us-east-1:12345:instance/i-1", ""},
			{"arn:aws:ec2:us-east-1:123456789012:", ""},
			{"arn:azure:ec2:us-east-1:123456789012:instance/i-1", ""},
			{"arn:AWS:ec2:us-east-1:123456789012:instance/i-1", ""},
			{"ARN:aws:ec2:us-east-1:123456789012:instance/i-1", ""},
			{"arn:aws:ec2:useast1:123456789012:instance/i-1", ""},
			{"arn:aws:ec2:us-east-1:123456789012:instance/a b", ""},
			{"arn:aws:ec2:us-east-1:123456789012:instance/\x00", ""},
		},
		link.KindAWSAccount: {
			{"123456789012", "123456789012"}, {" 123456789012 ", "123456789012"}, {"012345678901", "012345678901"},
			{"12345678901", ""}, {"1234567890123", ""}, {"12345678901a", ""}, {"", ""},
		},
		link.KindAWSEC2Instance: awsInstanceRows(),
		link.KindAWSEBSVolume:   awsVolumeRows(),
		link.KindAWSEFSFileSystem: {
			{"fs-0123456789abcdef0", "fs-0123456789abcdef0"}, {"fs-0abcdef1", "fs-0abcdef1"},
			{" fs-0123456789abcdef0\n", "fs-0123456789abcdef0"},
			{"fs-0123456789abcdef0:/", "fs-0123456789abcdef0"}, {"fs-0123456789abcdef0:", "fs-0123456789abcdef0"},
			{"fs-0123456789abcdef0:/data/Home", "fs-0123456789abcdef0"},
			{"fs-0123456789abcdef0::fsap-0123456789abcdef0", "fs-0123456789abcdef0"},
			{"fs-0123456789abcdef0:/data:fsap-0abcdef1", "fs-0123456789abcdef0"},
			{" fs-0123456789abcdef0:/data ", "fs-0123456789abcdef0"},
			{"fs-0123456789abcdef0:data", ""}, {"fs-0123456789abcdef0:fsap-0123456789abcdef0", ""},
			{"fs-0123456789abcdef0:/data:", ""}, {"fs-0123456789abcdef0::", ""},
			{"fs-0123abcd::FSAP-0123abcd", ""}, {"fs-0123abcd:/data:fsap-0123", ""},
			{"fs-0123abcd::fsap-0123ABCD", ""}, {"fs-0123abcd:: fsap-0123abcd", ""},
			{"fs-0123456789abcdef0:/data:fsap-0123456789abcdef0:x", ""}, {"fs-0123456789abcdef0:/da\tta", ""},
			{":/data", ""}, {"/data", ""}, {"fs-0123:/data", ""}, {"fsap-0123456789abcdef0", ""},
			{"FS-0123456789ABCDEF0", ""}, {"fs-0123456789ABCDEF0:/data", ""}, {"Fs-0123456789abcdef0", ""},
		},
		link.KindAWSEFSAccessPoint: {
			{"fsap-0123456789abcdef0", "fsap-0123456789abcdef0"}, {"fsap-0abcdef1", "fsap-0abcdef1"},
			{"fs-0123456789abcdef0::fsap-0123456789abcdef0", "fsap-0123456789abcdef0"},
			{"fs-0123456789abcdef0:/data/Home:fsap-0abcdef1", "fsap-0abcdef1"},
			{" fs-0123456789abcdef0::fsap-0abcdef1\n", "fsap-0abcdef1"},
			{"fs-0123456789abcdef0", ""}, {"fs-0123456789abcdef0:/data", ""}, {"fs-0123456789abcdef0:", ""},
			{"fs-0123456789abcdef0:/data:", ""}, {"fs-0123456789abcdef0::fs-0123456789abcdef0", ""},
			{"fs-0123456789abcdef0:/data:fsap-0123456789abcdef0:x", ""}, {"fsap-0123456789abcdef0:/data", ""},
			{"fs-0123:/data:fsap-0123456789abcdef0", ""}, {"fs-0123456789abcdef0:data:fsap-0123456789abcdef0", ""},
			{"fs-0123abcd ::fsap-0123abcd", ""}, {"fs-0123abcd:: fsap-0123abcd", ""},
			{"FSAP-0123456789ABCDEF0", ""}, {"fs-0123456789abcdef0::FSAP-0123456789abcdef0", ""},
			{"fs-0123456789abcdef0::fsap-0123456789ABCDEF0", ""}, {"FS-0123456789abcdef0::fsap-0123456789abcdef0", ""},
		},
		link.KindAWSVPCID: {
			{"sg-0123456789abcdef0", "sg-0123456789abcdef0"}, {" sg-0123abcd\n", "sg-0123abcd"},
			{"subnet-0123abcd", "subnet-0123abcd"}, {"vpc-0123456789abcdef0", "vpc-0123456789abcdef0"},
			{"eni-0123456789abcdef0", "eni-0123456789abcdef0"},
			{"tgw-attach-0123456789abcdef0", "tgw-attach-0123456789abcdef0"},
			{"SG-0123456789ABCDEF0", ""}, {"SG-0123abcd", ""}, {"Sg-0123456789abcdef0", ""}, {"sg-0123ABCD", ""},
			{"sg-0123456789ABCDEF0", ""}, {"Subnet-0123abcd", ""}, {"VPC-0123456789abcdef0", ""},
			{"i-0123456789abcdef0", ""}, {"sg-123", ""}, {"sg0123456789abcdef0", ""}, {"foo-0123456789abcdef0", ""},
		},
		link.KindAWSELBDNS: awsLoadBalancerRows(),
		link.KindAWSProfile: {
			{"dev@0a1b2c3d", "dev@0a1b2c3d"}, {"Dev@0A1B2C3D", "Dev@0a1b2c3d"}, {"dev", ""}, {"dev@xyz12345", ""},
			{"@0a1b2c3d", ""}, {"dev@0a1b2c3", ""}, {"my dev@0a1b2c3d", ""},
		},
		link.KindK8sCluster: {
			{"0123abcd-0123-4abc-8def-0123456789ab", "0123abcd-0123-4abc-8def-0123456789ab"},
			{"0123ABCD-0123-4ABC-8DEF-0123456789AB", "0123abcd-0123-4abc-8def-0123456789ab"},
			{"0123abcd01234abc8def0123456789ab", "0123abcd-0123-4abc-8def-0123456789ab"},
			{"0123abcd_0123-4abc-8def-0123456789ab", ""}, {"0123abcd-0123-4abc-8def-0123456789a", ""},
			{"0123abcd-0123-4abc-8def-0123456789zz", ""},
		},
		link.KindCephFSID: {
			{"0123abcd-0123-4abc-8def-0123456789ab", "0123abcd-0123-4abc-8def-0123456789ab"},
			{" 0123ABCD-0123-4ABC-8DEF-0123456789AB\n", "0123abcd-0123-4abc-8def-0123456789ab"},
			{"0123abcd01234abc8def0123456789ab", "0123abcd-0123-4abc-8def-0123456789ab"},
			{"0123abcd-0123-4abc-8def-0123456789a", ""}, {"0123abcd-0123-4abc-8def-0123456789zz", ""},
			{"0123abcd-0123-4abc-8def-0123456789ab/pve1", ""}, {"", ""}, {"rbd", ""},
			{nilUUID, ""}, {strings.ToUpper(maxUUID), ""}, {strings.ReplaceAll(nilUUID, "-", ""), ""},
		},
		link.KindCephHost: {
			{cephFSIDA + "/pve1", cephFSIDA + "/pve1"},
			{" " + cephFSIDA + "/pve1", ""}, {cephFSIDA + "/pve1\n", ""}, {cephFSIDA + " /pve1", ""},
			{strings.ToUpper(cephFSIDA) + "/PVE-Node-1", cephFSIDA + "/pve-node-1"},
			{strings.ReplaceAll(cephFSIDA, "-", "") + "/n1", cephFSIDA + "/n1"},
			{cephFSIDA + "/" + strings.Repeat("a", 63), cephFSIDA + "/" + strings.Repeat("a", 63)},
			{cephFSIDA + "/" + strings.Repeat("a", 64), ""},
			{cephFSIDA + "/pve1.example.com", ""}, {cephFSIDA + "/pve1.", ""}, {cephFSIDA + "/-pve1", ""},
			{cephFSIDA + "/pve1-", ""}, {cephFSIDA + "/pve_1", ""}, {cephFSIDA + "/pve 1", ""}, {cephFSIDA + "/", ""},
			{cephFSIDA + "/pve1/extra", ""}, {cephFSIDA, ""}, {"pve1", ""}, {"/pve1", ""},
			{nilUUID + "/pve1", ""}, {maxUUID + "/pve1", ""}, {"not-a-uuid/pve1", ""}, {cephFSIDA + "x/pve1", ""},
		},
		link.KindCephPool: {
			{cephFSIDA + "/rbd", cephFSIDA + "/rbd"},
			{" " + cephFSIDA + "/rbd", ""}, {cephFSIDA + "/rbd\n", ""}, {cephFSIDA + "\t/rbd", ""},
			{strings.ToUpper(cephFSIDA) + "/RBD", cephFSIDA + "/RBD"}, {cephFSIDA + "/.mgr", cephFSIDA + "/.mgr"},
			{cephFSIDA + "/vm_pool-1.data", cephFSIDA + "/vm_pool-1.data"},
			{cephFSIDA + "/b\u00fccher", cephFSIDA + "/b\u00fccher"}, {cephFSIDA + "/rbd\u00a0", ""},
			{cephFSIDA + "/\u3000rbd", ""}, {nilUUID + "/rbd", ""}, {maxUUID + "/rbd", ""},
			{cephFSIDA + "/", ""}, {cephFSIDA, ""}, {"rbd", ""}, {"/rbd", ""}, {cephFSIDA + "/rbd/ns", ""},
			{cephFSIDA + "//rbd", ""}, {cephFSIDA + "/rbd@snap", ""}, {cephFSIDA + "/r\x00bd", ""},
			{cephFSIDA + "/r\tbd", ""}, {cephFSIDA + "/\xff", ""}, {"nope/rbd", ""},
		},
		link.KindCephRBDImage: {
			{cephFSIDA + "/rbd/vm-100-disk-0", cephFSIDA + "/rbd/vm-100-disk-0"},
			{" " + cephFSIDA + "/rbd/vm-100-disk-0", ""}, {cephFSIDA + "/rbd/vm-100-disk-0\n", ""},
			{cephFSIDA + "\n/rbd/vm-100-disk-0", ""},
			// A linked clone is the volume "base-9000-disk-0/vm-101-disk-0" of Proxmox: the image is the part after the
			// last "/". The 4-part form names a namespace "base-9000-disk-0", another image.
			{cephFSIDA + "/rbd/vm-101-disk-0", cephFSIDA + "/rbd/vm-101-disk-0"},
			{cephFSIDA + "/rbd/base-9000-disk-0/vm-101-disk-0", cephFSIDA + "/rbd/base-9000-disk-0/vm-101-disk-0"},
			{strings.ToUpper(cephFSIDA) + "/Rbd/VM-1", cephFSIDA + "/Rbd/VM-1"},
			{cephFSIDA + "/rbd/tenant1/vm-100-disk-0", cephFSIDA + "/rbd/tenant1/vm-100-disk-0"},
			{cephFSIDA + "/.mgr/a b", cephFSIDA + "/.mgr/a b"},
			{cephFSIDA + "/rbd", ""}, {cephFSIDA, ""}, {"rbd/vm-100-disk-0", ""}, {cephFSIDA + "/rbd/", ""},
			{cephFSIDA + "//vm-1", ""}, {cephFSIDA + "/rbd//vm-1", ""}, {cephFSIDA + "/rbd/ns/", ""},
			{cephFSIDA + "/rbd/a/b/c", ""}, {cephFSIDA + "/rbd/vm-1@snap", ""}, {cephFSIDA + "/rbd@x/vm-1", ""},
			{cephFSIDA + "/rbd/ns@x/vm-1", ""}, {cephFSIDA + "/rbd/vm\n1", ""}, {cephFSIDA + "/rbd/ vm-1", ""},
			{cephFSIDA + "/rbd/vm-1 ", ""}, {cephFSIDA + "/rbd/vm-1 /x", ""}, {cephFSIDA + "/rbd/ns /vm-1", ""},
			{cephFSIDA + "/rbd /vm-1", ""}, {cephFSIDA + "/ rbd/vm-1", ""}, {cephFSIDA + "/rbd/vm-1\u00a0", ""},
			{cephFSIDA + "/rbd/vm-1\u0085", ""}, {cephFSIDA + "/rbd/vm-1\u2003", ""}, {cephFSIDA + "/rbd/vm-1\u3000", ""},
			{cephFSIDA + "/rbd/\u00a0vm-1", ""}, {cephFSIDA + "/rbd/a\u200bb", cephFSIDA + "/rbd/a\u200bb"},
			{nilUUID + "/rbd/vm-1", ""}, {maxUUID + "/rbd/vm-1", ""},
		},
		link.KindDNSName: {
			{
				"Web.Example.COM.",
				"web.example.com",
			}, {"*.example.com", "*.example.com"}, {"_dmarc.example.com", "_dmarc.example.com"},
			{
				"b\u00fccher.example",
				"xn--bcher-kva.example",
			}, {"localhost", ""}, {"1.2.3.4", ""}, {"-bad.example.com", ""},
			{"a..b.com", ""}, {"exa mple.com", ""}, {"foo.*.example.com", ""}, {"", ""}, {".", ""},
		},
		link.KindIPAddress: {
			{
				"192.0.2.10",
				"192.0.2.10",
			}, {"::ffff:192.0.2.10", "192.0.2.10"}, {"2001:DB8::1", "2001:db8::1"}, {"fe80::1%eth0", "fe80::1"},
			{"0.0.0.0", ""}, {"127.0.0.1", ""}, {"::1", ""}, {"224.0.0.1", ""}, {"192.0.2.256", ""}, {"host", ""},
		},
		link.KindHTTPOrigin: {
			{
				"HTTPS://API.Example.COM:443/",
				"https://api.example.com",
			}, {"http://example.com:80", "http://example.com"},
			{"https://example.com:8443/path?q=1#f", "https://example.com:8443"},
			{
				"https://[2001:DB8::1]:6443",
				"https://[2001:db8::1]:6443",
			}, {"https://192.0.2.10:6443", "https://192.0.2.10:6443"},
			{"https://localhost:8443", "https://localhost:8443"}, {"wss://Example.com:443", "wss://example.com"},
			{"https://user:pw@example.com", ""}, {"example.com", ""}, {"https://", ""}, {"https://example.com:0", ""},
			{
				"https://example.com:99999",
				"",
			}, {"https://example.com:+443", ""}, {"1http://example.com", ""}, {"https://exa mple.com", ""},
		},
		link.KindX509SPKI: {
			{spki, spki}, {strings.ToUpper(spki), spki}, {colons, spki},
			{
				base64.StdEncoding.EncodeToString(spkiRaw()),
				spki,
			}, {base64.RawStdEncoding.EncodeToString(spkiRaw()), spki},
			{base64.URLEncoding.EncodeToString(spkiRaw()), spki},
			{spki[:63], ""}, {spki + "0", ""}, {strings.Repeat("g", 64), ""}, {"not a key", ""}, {"", ""},
		},
		link.KindOCIRepository: {
			{"nginx", "docker.io/library/nginx"}, {"nginx:1.25", "docker.io/library/nginx"},
			{"bitnami/redis:7.0@" + digestText, "docker.io/bitnami/redis"},
			{
				"123456789012.dkr.ecr.us-west-2.amazonaws.com/team/App:latest",
				"123456789012.dkr.ecr.us-west-2.amazonaws.com/team/app",
			},
			{
				"localhost:5000/app:dev",
				"localhost:5000/app",
			}, {"docker-pullable://nginx@" + digestText, "docker.io/library/nginx"},
			{"index.docker.io/library/nginx", "docker.io/library/nginx"},
			{"", ""}, {digestText, ""}, {"sha256:abc", ""}, {"registry.example/a b", ""},
			{"registry.example/-a", ""}, {"nginx@sha256:abc", ""},
		},
		link.KindOCIDigest: {
			{
				digestText,
				digestText,
			}, {"SHA256:" + strings.ToUpper(digestHex), digestText}, {"nginx@" + digestText, digestText},
			{"docker-pullable://registry.example/app@" + digestText, digestText},
			{"nginx:1.25", ""}, {"sha256:abc", ""}, {"sha512:" + strings.Repeat("a", 128), ""}, {"", ""},
		},
		link.KindGitCommit:     gitCommitRows(),
		link.KindGitRepository: gitRepositoryRows(),
	}
}

// gitCommitRows are the values of git.commit: the id, and the revisions of Flux, Argo CD and Terraform.
func gitCommitRows() []row {
	const id = "0123456789abcdef0123456789abcdef01234567"
	return []row{
		{id, id}, {" " + id + "\n", id}, {strings.ToUpper(id), id},
		// Flux: status.lastAppliedRevision of a Git source.
		{"main@sha1:" + id, id}, {"refs/heads/main@sha1:" + id, id}, {"sha1:" + id, id},
		{"refs/tags/v1.2.3@sha1:" + id, id}, {"@sha1:" + id, id}, {"feature/a@b@sha1:" + id, id},
		// Flux: the revision of an OCI artifact, of a bucket and of a chart, and the form from before Flux 2.0.
		{"latest@sha256:" + digestHex, ""}, {"sha256:" + digestHex, ""}, {"6.5.0@sha256:" + digestHex, ""},
		{"main/" + id, ""}, {"6.5.0", ""},
		// Argo CD: status.sync.revision of a Helm source is the version of a chart, of an OCI source a digest.
		{"1.2.3", ""}, {"v1.2.3-rc.1+build.5", ""}, {"HEAD", ""}, {"main", ""},
		// Short, long, SHA-256, null and malformed ids.
		{id[:7], ""}, {id[:39], ""}, {id + "0", ""}, {digestHex, ""}, {strings.Repeat("0", 40), ""},
		{strings.Repeat("g", 40), ""}, {"", ""}, {"sha1:", ""}, {"main@sha1:" + id[:12], ""},
		{"my branch@sha1:" + id, ""}, {"actions/checkout@" + id, ""}, {"SHA1:" + id, ""}, {"sha1:sha1:" + id, ""},
		{"main@sha1:" + id + " extra", ""}, {"main:" + id, ""},
	}
}

// gitRepositoryRows are the values of git.repository: the URLs of Git, Flux, Argo CD, Terraform and OCI labels.
func gitRepositoryRows() []row {
	const repo = "github.com/acme/app"
	rows := []row{
		{repo, repo}, {"https://github.com/Acme/App.git", repo}, {"https://GitHub.com/acme/app/", repo},
		{"http://github.com:80/acme/app", repo}, {"ssh://git@github.com/acme/app.git", repo},
		{"ssh://git@github.com:22/acme/app", repo}, {"https://github.com:443/acme/app", repo},
		{"git://github.com:9418/acme/app.git", repo}, {"git@github.com:acme/app.git", repo},
		{"git@github.com:/acme/app", repo}, {"ssh://git@ssh.github.com:443/acme/app", repo},
		{"git+https://github.com/acme/app", repo}, {"git+ssh://git@github.com/acme/app", repo},
		{"https://github.com./acme/app.git/", repo}, {" https://github.com/acme/app\n", repo},
		// Credentials are never written.
		{"https://user:s3cret@github.com/acme/app", repo}, {"https://x-access-token:ghs_abc@github.com/acme/app", repo},
		{"https://user:p@ss@github.com/acme/app", repo}, {"https://github.com/acme/app#readme", repo},
		// Terraform module sources.
		{"git::https://github.com/acme/app.git?ref=v1.2.0", repo}, {"git::git@github.com:acme/app.git", repo},
		{"git::ssh://git@github.com/acme/app.git//modules/vpc?depth=1&ref=v1", repo},
		{"github.com/acme/app//modules/vpc?ref=v1.2.0", repo},
		{"git::https://example.com/vpc.git//modules/a", "example.com/vpc"},
		// Another host keeps the case of the path, and a port of its own.
		{"https://Git.Example.com/Team/App.git", "git.example.com/Team/App"},
		{"https://git.example.com:8443/team/sub/app", "git.example.com:8443/team/sub/app"},
		{"ssh://git@git.example.com:7999/team/app.git", "git.example.com:7999/team/app"},
		{"https://10.0.0.1/team/app", "10.0.0.1/team/app"},
		{"https://gitlab.com/Group/Sub/App", "gitlab.com/group/sub/app"},
		{"https://bitbucket.org/Team/App", "bitbucket.org/team/app"},
		{"https://gitlab.com/group/app/-/tree/main", "gitlab.com/group/app"},
		{"https://gitlab.com/group/sub/app/-/", "gitlab.com/group/sub/app"},
		{"ssh://git@altssh.bitbucket.org:443/team/app", "bitbucket.org/team/app"},
		// With no scheme, a query and "//" are read on the known hosts and in the scp form.
		{"gitlab.com/group/app?ref=v1", "gitlab.com/group/app"},
		{"git@git.example.com:team/app.git//modules/a?ref=v1", "git.example.com/team/app"},
		// Names that are long, mixed or made of digits are names, and not secrets.
	}
	for _, name := range []string{
		"aws-sdk-go-v2", "k8s-device-plugin", "oauth2-proxy", "terraform-aws-ec2-instance", "x86_64-w64-mingw32",
		"DeepLearning4jExamples", "Log4j2ConfigurationExample", "h264bitstreamparser",
		"cs224n-2023-assignment-1-solutions",
	} {
		rows = append(rows, row{"git.example.com/team/" + name, "git.example.com/team/" + name})
	}
	for _, refused := range []string{
		// A query or "//" outside a Terraform source may tell two repositories apart.
		"https://git.corp.io/gitweb?p=a.git", "https://github.com/acme/app?token=abc", "ssh://git.corp.io/a?b",
		"https://git.corp.io/team/a//b.git", "https://git.corp.io/scm/proj//repo.git", "git+https://a.io/x/y//z",
		// Segments that look like secrets.
		"https://dl.cloudsmith.io/gqz5XcN2Z3pQ8vTk/acme/repo/helm/charts/",
		"https://git.corp.io/ghp_abcdefghijklmnopqrstuvwxyz/app",
		"https://git.corp.io/glpat-abcdefghijklmnopqrst/app",
		"https://git.corp.io/github_pat_11ABCDEFG0abcdefghij_klmnop/app",
		"https://git.corp.io/0f4c9a1d7be35a82c6d09e1f4b7a3c58d2e6f190/app",
		"git.corp.io/team/3f2b8c1e-9d4a-4f6b-a1c2-7e8f9a0b1c2d", "git::https://git.corp.io/aB3dE5fG7hJ9kL1m/app",
		// With no scheme and no "git::", another host has no query and no "//".
		"git.corp.io/gitweb?p=a.git", "git.corp.io/scm/proj//repo.git", "git.corp.io/team/app.git//modules",
		// A host of downloads whose paths hold a token.
		"https://dl.cloudsmith.io/basic/acme/repo/helm/charts/", "dl.cloudsmith.io/acme/repo",
		"https://git.corp.io/hf_abcdefghijklmnopqrst/app", "https://git.corp.io/AKIAABCDEFGHIJKLMNOP/app",
		"https://git.corp.io/dckr_pat_abcdefghijklmnopqrst/app", "https://git.corp.io/AIzaabcdefghijklmnopqrstuvwxyz/app",
		"https://git.corp.io/hvs.abcdefghijklmnopqrstuvwxyz/app", "https://git.corp.io/sk_live_abcdefghijklmnop/app",
		// The first segments that the three hosts keep for themselves.
		"github.com/orgs/acme", "github.com/Settings/tokens", "gitlab.com/groups/g/-/x", "gitlab.com/-/snippets/1",
		"bitbucket.org/-/app",
		// The three hosts whose shapes are known.
		"github.com/acme", "https://github.com/acme/app/tree/main", "bitbucket.org/team", "bitbucket.org/t/a/src",
		"gitlab.com/group", "gitlab.com/group/-/app",
		// Not ASCII: the Kelvin sign folds to "k".
		"https://github.com/o/\u212aube",
		"", "app", "acme/app", "github.com", "https://github.com", "https://github.com/", "github.com/.git",
		"/srv/git/app.git", "./modules/vpc", "../app", "file:///srv/git/app", "modules/vpc", "localhost/app",
		"https://localhost/acme/app", "oci://ghcr.io/acme/app", "s3::https://s3.amazonaws.com/b/app.zip",
		"hg::http://example.com/vpc.hg", "git@github.com", "git@github.com/acme/app", "user:tok@github.com/acme/app",
		"nginx@sha256:" + digestHex, "ghcr.io/acme/app:1.0", "arn:aws:iam::123456789012:role/app", "10.0.0.0/8",
		"1.2/3", "https://github.com/acme/../app", "https://github.com//app", "https://github.com/acme/a%20b",
		"https://github.com:x/acme/app", "https://user:pa/ss@github.com/acme/app", "https://a.b:1/secret#x@github.com/r",
		"https://a.b:12/34@github.com/r", "github.com/acme/app and more", "https://[::1]/acme/app",
	} {
		rows = append(rows, row{refused, ""})
	}
	return rows
}

// awsInstanceRows are the values of aws.ec2.instance: the identifier, and the provider ID of a node of Kubernetes in
// its two forms. The provider ID of a node that is no instance, and a value in capitals, are refused.
func awsInstanceRows() []row {
	return []row{
		{"i-0123456789abcdef0", "i-0123456789abcdef0"}, {"i-0abcdef1", "i-0abcdef1"},
		{" i-0123456789abcdef0\n", "i-0123456789abcdef0"},
		{"aws:///us-west-2a/i-0123456789abcdef0", "i-0123456789abcdef0"},
		{"aws://us-west-2a/i-0123456789abcdef0", "i-0123456789abcdef0"},
		{" aws:///us-gov-west-1a/i-0abcdef1\n", "i-0abcdef1"},
		{"aws:///us-west-2-lax-1a/i-0123456789abcdef0", "i-0123456789abcdef0"},
		{"aws://us-east-1/i-0123abcd", "i-0123abcd"},
		{"aws:///eusc-de-east-1a/i-0123abcd", "i-0123abcd"},
		{"aws://us-east-1-wl1-bos-wlz-1/i-0123abcd", "i-0123abcd"},
		{"aws://a---/i-0123abcd", ""}, {"aws://us--1a/i-0123abcd", ""}, {"aws://us-east-a/i-0123abcd", ""},
		{"aws://us-east-01a/i-0123abcd", ""}, {"aws://us-east-1ab/i-0123abcd", ""},
		{"aws://us-west-2-lax-1/i-0123abcd", ""}, {"aws://us-west-2-lax-1a-x/i-0123abcd", ""},
		{"aws:///us-east-1-wl-bos-wlz-1/i-0123abcd", ""}, {"aws:///us-east-1-wl1-bos-wlz-1a/i-0123abcd", ""},
		{"aws:///us-west-2a/fargate-ip-192-168-12-34.us-west-2.compute.internal", ""},
		{"gce://my-project/us-central1-a/gke-node-1", ""},
		{"azure:///subscriptions/0a1b2c3d/resourceGroups/rg/providers/Microsoft.Compute/virtualMachines/vm-1", ""},
		{"aws:///i-0123456789abcdef0", ""}, {"aws:////i-0123456789abcdef0", ""}, {"aws:///us-west-2a/", ""},
		{"aws:///us-west-2a", ""}, {"aws://", ""}, {"aws:///", ""}, {"aws:////", ""},
		{"aws:///us-west-2a/i-0123456789abcdef0/extra", ""}, {"aws:///us-west-2a//i-0123456789abcdef0", ""},
		{"aws:///us-west-2a/vol-0123456789abcdef0", ""}, {"aws:///us-west-2a/I-0123456789abcdef0", ""},
		{"aws:///US-WEST-2A/i-0123456789abcdef0", ""}, {"aws:///us west/i-0123456789abcdef0", ""},
		{"aws:///" + strings.Repeat("a", 33) + "/i-0123456789abcdef0", ""},
		{"AWS:///us-west-2a/i-0123456789abcdef0", ""}, {"us-west-2a/i-0123456789abcdef0", ""},
		{"I-0123456789ABCDEF0", ""}, {"I-0123456789abcdef0", ""}, {"i-0123456789ABCDEF0", ""},
		{"i-0abcdef12", ""}, {"vol-0123456789abcdef0", ""}, {"i-0123456789abcdeg0", ""}, {"i-", ""},
	}
}

// awsVolumeRows are the values of aws.ebs.volume: the identifier, and the identifier of a volume of the in-tree plugin
// of Kubernetes, which has the zone before it.
func awsVolumeRows() []row {
	return []row{
		{"vol-0123456789abcdef0", "vol-0123456789abcdef0"}, {"vol-0abcdef1", "vol-0abcdef1"},
		{"aws://us-east-1a/vol-0123456789abcdef0", "vol-0123456789abcdef0"},
		{" aws://us-east-1a/vol-0abcdef1\n", "vol-0abcdef1"},
		{"aws:///us-east-1a/vol-0123456789abcdef0", "vol-0123456789abcdef0"},
		{"aws:///us-east-1a/vol-0123abcd", "vol-0123abcd"},
		{"aws:///vol-0123456789abcdef0", ""}, {"aws:///a---/vol-0123abcd", ""},
		{"aws://us-east-1a/i-0123456789abcdef0", ""}, {"aws://us-east-1a/", ""}, {"aws://", ""}, {"aws:///", ""},
		{"aws://us-east-1a/vol-0123456789abcdef0/extra", ""}, {"aws://US-EAST-1A/vol-0123456789abcdef0", ""},
		{"aws://us-east-1a/VOL-0123456789abcdef0", ""}, {"us-east-1a/vol-0123456789abcdef0", ""},
		{"VOL-0123456789ABCDEF0", ""}, {"Vol-0123456789abcdef0", ""}, {"vol-0123456789ABCDEF0", ""},
		{"i-0123456789abcdef0", ""}, {"vol-", ""},
	}
}

// awsLoadBalancerRows are the values of aws.elb.dns: the name that a load balancer has, in lower case, and the alias
// that Route 53 writes for it, with "dualstack." before the name.
func awsLoadBalancerRows() []row {
	return []row{
		{"my-alb-1234567890.us-west-2.elb.amazonaws.com", "my-alb-1234567890.us-west-2.elb.amazonaws.com"},
		{"MY-ALB-1234567890.US-WEST-2.ELB.AMAZONAWS.COM.", "my-alb-1234567890.us-west-2.elb.amazonaws.com"},
		{"my-nlb-0123456789abcdef.elb.us-west-2.amazonaws.com", "my-nlb-0123456789abcdef.elb.us-west-2.amazonaws.com"},
		{"my-alb-1.cn-north-1.elb.amazonaws.com.cn", "my-alb-1.cn-north-1.elb.amazonaws.com.cn"},
		{
			"dualstack.my-alb-1234567890.us-west-2.elb.amazonaws.com",
			"my-alb-1234567890.us-west-2.elb.amazonaws.com",
		},
		{
			"dualstack.my-alb-1234567890.us-west-2.elb.amazonaws.com.",
			"my-alb-1234567890.us-west-2.elb.amazonaws.com",
		},
		{
			"DualStack.MY-ALB-1234567890.US-WEST-2.ELB.AMAZONAWS.COM.",
			"my-alb-1234567890.us-west-2.elb.amazonaws.com",
		},
		{
			"dualstack.my-nlb-0123456789abcdef.elb.us-west-2.amazonaws.com",
			"my-nlb-0123456789abcdef.elb.us-west-2.amazonaws.com",
		},
		{"dualstack.my-alb-1.cn-north-1.elb.amazonaws.com.cn", "my-alb-1.cn-north-1.elb.amazonaws.com.cn"},
		{
			"dualstack-my-alb-1.us-west-2.elb.amazonaws.com",
			"dualstack-my-alb-1.us-west-2.elb.amazonaws.com",
		},
		{"dualstack.", ""}, {"dualstack", ""}, {"dualstack.my-alb.example.com", ""},
		{"dualstack.dualstack.my-alb-1.us-west-2.elb.amazonaws.com", ""},
		{"dualstack.dualstack.us-west-2.elb.amazonaws.com", ""}, {"dualstack.us-west-2.elb.amazonaws.com", ""},
		{"my-alb.example.com", ""}, {"us-west-2.elb.amazonaws.com", ""}, {"my-alb.elb.amazonaws.com", ""},
		{"-my-alb.us-west-2.elb.amazonaws.com", ""}, {"my-alb-1.uswest2.elb.amazonaws.com", ""},
	}
}

func TestEveryNormalizerAcceptsAndRefusesWhatItSays(t *testing.T) {
	rows := normalizerRows()
	for _, kind := range link.Core().Kinds() {
		require.Contains(t, rows, kind.Name, "every core kind has rows")
	}
	for name, cases := range rows {
		kind, ok := link.Core().Lookup(name)
		require.True(t, ok, name)
		for _, c := range cases {
			got, accepted := kind.Normalize(c.in)
			assert.Equal(t, c.want != "", accepted, "%s accepts %q", name, c.in)
			assert.Equal(t, c.want, got, "%s writes %q", name, c.in)
		}
	}
}

func TestNormalizingTwiceChangesNothing(t *testing.T) {
	for name, cases := range normalizerRows() {
		kind, _ := link.Core().Lookup(name)
		for _, c := range cases {
			if c.want == "" {
				continue
			}
			again, ok := kind.Normalize(c.want)
			assert.True(t, ok, "%s accepts its own output %q", name, c.want)
			assert.Equal(t, c.want, again, name)
		}
	}
}

func TestAValueOverTheBoundIsNoKey(t *testing.T) {
	long := "arn:aws:s3:::" + strings.Repeat("a", link.MaxKeyValueBytes)
	arn, _ := link.Core().Lookup(link.KindAWSARN)
	_, ok := arn.Normalize(long)
	assert.False(t, ok)
	_, ok = arn.Normalize(long[:link.MaxKeyValueBytes])
	assert.True(t, ok, "the bound is inclusive")
}

func TestTheZeroKindAcceptsNothing(t *testing.T) {
	_, ok := link.Kind{}.Normalize("anything")
	assert.False(t, ok)
}

func TestNoKindIsTheKindOfALogGroup(t *testing.T) {
	for _, kind := range link.Core().Kinds() {
		assert.NotContains(t, kind.Name, "logs", "an exclusive kind of a name joins the groups of two accounts")
	}
	assert.Empty(t, link.ParseIdentifier("/aws/eks/prod/cluster"), "a log group is held and referred to by its ARN")
}

// Every Ceph kind but the cluster's holds the fsid, so a name that two clusters share, "rbd" or "pve1", is two values.
func TestEqualNamesOfTwoCephClustersAreTwoValues(t *testing.T) {
	for kind, tail := range map[string]string{
		link.KindCephHost: "pve1", link.KindCephPool: "rbd", link.KindCephRBDImage: "rbd/vm-100-disk-0",
	} {
		k, ok := link.Core().Lookup(kind)
		require.True(t, ok, kind)
		a, okA := k.Normalize(cephFSIDA + "/" + tail)
		b, okB := k.Normalize(cephFSIDB + "/" + tail)
		require.True(t, okA && okB, kind)
		assert.NotEqual(t, a, b, kind)
		same, _ := k.Normalize(strings.ToUpper(cephFSIDA) + "/" + tail)
		assert.Equal(t, a, same, "one cluster written two ways is one value: %s", kind)
		_, bare := k.Normalize(tail)
		assert.False(t, bare, "a name with no fsid is no key: %s", kind)
	}
}

// A pool and an image are told apart by their parts: a pool "a/b" is refused, and the 3-part and 4-part images differ
// in their last name and in their namespace, so a namespace is never read as part of a name or the other way.
func TestCephPartsAreUnambiguous(t *testing.T) {
	image, _ := link.Core().Lookup(link.KindCephRBDImage)
	pool, _ := link.Core().Lookup(link.KindCephPool)
	_, ok := pool.Normalize(cephFSIDA + "/a/b")
	assert.False(t, ok)
	withNS, okNS := image.Normalize(cephFSIDA + "/a/b/c")
	without, okPlain := image.Normalize(cephFSIDA + "/a/b")
	require.True(t, okNS)
	require.True(t, okPlain)
	assert.NotEqual(t, withNS, without)
	// "a/b" as one name is no image: the pool "a" with the image "b" and the pool "a" with the namespace "b" differ.
	other, okOther := image.Normalize(cephFSIDA + "/a/b/c")
	require.True(t, okOther)
	assert.Equal(t, cephFSIDA+"/a/b/c", other)
	_, ok = image.Normalize(cephFSIDA + "/a/b/c/d")
	assert.False(t, ok, "no more than pool, namespace and name")
}

func FuzzNormalize(f *testing.F) {
	for _, cases := range normalizerRows() {
		for _, c := range cases {
			f.Add(c.in)
		}
	}
	// Shapes of the forms a body carries that no row above says: a form that is cut short, joined to itself, or empty
	// where a part is.
	for _, in := range []string{
		"aws:///", "aws://a/", "aws://a/i-", "aws:///a/vol-0123456789abcdef0:", "fs-0123456789abcdef0::",
		"::", ":/:fsap-0123456789abcdef0", "fs-0123456789abcdef0:/a:fsap-0123456789abcdef0:fsap-0123456789abcdef0",
		"dualstack.dualstack.", "dualstack.dualstack.us-west-2.elb.amazonaws.com",
		"aws:///us-west-2a/\x00i-0123456789abcdef0", "fs-0123456789abcdef0:/\x00:fsap-0123456789abcdef0",
	} {
		f.Add(in)
	}
	kinds := link.Core().Kinds()
	f.Fuzz(func(t *testing.T, in string) {
		for _, kind := range kinds {
			out, ok := kind.Normalize(in)
			if !ok {
				assert.Empty(t, out)
				continue
			}
			assert.LessOrEqual(t, len(out), link.MaxKeyValueBytes)
			again, ok := kind.Normalize(out)
			if !ok || again != out {
				t.Fatalf("%s: %q normalizes to %q, which normalizes to %q (%v)", kind.Name, in, out, again, ok)
			}
		}
	})
}
