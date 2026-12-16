package link

import "strings"

// Shapes of the identifiers of AWS.
const (
	accountDigits    = 12
	shortHexDigits   = 8
	longHexDigits    = 17
	maxDNSLabelBytes = 63
	maxServiceBytes  = 64
	maxRegionBytes   = 25
	maxZoneBytes     = 32
	regionPrefixLen  = 2
	zoneLocationLen  = 3
	maxRegionDigits  = 2
	managedAccount   = "aws"
	// awsURL is the scheme that Kubernetes writes the identifier of an instance and of a volume of AWS with.
	awsURL = "aws://"
	// dualstackPrefix is what Route 53 writes before the name of a load balancer in the alias of a record.
	dualstackPrefix = "dualstack."
)

// The prefixes of the identifiers of EC2 and EFS.
const (
	instancePrefix    = "i-"
	volumePrefix      = "vol-"
	fileSystemPrefix  = "fs-"
	accessPointPrefix = "fsap-"
)

func isDigit(c byte) bool    { return c >= '0' && c <= '9' }
func isLowerHex(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' }
func isLower(c byte) bool    { return c >= 'a' && c <= 'z' }
func isUpper(c byte) bool    { return c >= 'A' && c <= 'Z' }
func isAlnum(c byte) bool    { return isDigit(c) || isLower(c) || isUpper(c) }

func hasUpper(s string) bool {
	for i := range len(s) {
		if isUpper(s[i]) {
			return true
		}
	}
	return false
}

// allBytes reports whether s is not empty and every byte of it satisfies ok.
func allBytes(s string, ok func(byte) bool) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

// normalizeAccount accepts the 12 digits of an AWS account.
func normalizeAccount(value string) (string, bool) {
	id := strings.TrimSpace(value)
	if len(id) != accountDigits || !allBytes(id, isDigit) {
		return "", false
	}
	return id, true
}

// normalizeARN accepts an Amazon Resource Name of six parts, "arn:partition:service:region:account:resource". It keeps
// the case of every part but the service and the region, which it writes in lower case, for a resource is named in its
// own case. The region and the account may be empty, as they are for an S3 bucket, and an account may be "aws", as it
// is for a managed policy.
func normalizeARN(value string) (string, bool) {
	arn := strings.TrimSpace(value)
	rest, ok := strings.CutPrefix(arn, "arn:")
	if !ok {
		return "", false
	}
	partition, rest, ok := strings.Cut(rest, ":")
	if !ok || !validPartition(partition) {
		return "", false
	}
	service, rest, ok := strings.Cut(rest, ":")
	if !ok || !validARNService(service) {
		return "", false
	}
	region, rest, ok := strings.Cut(rest, ":")
	if !ok || region != "" && !validRegion(region) {
		return "", false
	}
	account, resource, ok := strings.Cut(rest, ":")
	if !ok || !validARNAccount(account) || !validARNResource(resource) {
		return "", false
	}
	if !hasUpper(service) && !hasUpper(region) {
		return arn, true
	}
	return "arn:" + partition + ":" + strings.ToLower(
		service,
	) + ":" + strings.ToLower(
		region,
	) + ":" + account + ":" + resource, true
}

// validPartition reports whether s is "aws" or a partition that begins "aws-", such as "aws-cn" or "aws-us-gov".
func validPartition(s string) bool {
	if s == managedAccount {
		return true
	}
	rest, ok := strings.CutPrefix(s, "aws-")
	if !ok {
		return false
	}
	for _, word := range strings.Split(rest, "-") {
		if !allBytes(word, isLower) {
			return false
		}
	}
	return true
}

func validARNService(s string) bool {
	return len(s) <= maxServiceBytes && allBytes(s, func(c byte) bool { return isAlnum(c) || c == '-' })
}

// validRegion reports whether s is a region of AWS in either case, "us-east-1": two letters, then words, then a number.
func validRegion(s string) bool {
	if len(s) > maxRegionBytes {
		return false
	}
	return validLowerRegion(strings.ToLower(s))
}

func validLowerRegion(s string) bool {
	prefix, rest, _ := strings.Cut(s, "-")
	last := strings.LastIndexByte(rest, '-')
	if len(prefix) != regionPrefixLen || !allBytes(prefix, isLower) || last < 0 {
		return false
	}
	number := rest[last+1:]
	if len(number) > maxRegionDigits || !allBytes(number, isDigit) {
		return false
	}
	for word := range strings.SplitSeq(rest[:last], "-") {
		if !allBytes(word, isLower) {
			return false
		}
	}
	return true
}

func validARNAccount(s string) bool {
	return s == "" || s == managedAccount || len(s) == accountDigits && allBytes(s, isDigit)
}

// validARNResource reports whether s is a resource: not empty, with no space and no control character.
func validARNResource(s string) bool {
	return allBytes(s, func(c byte) bool { return c > ' ' && c != 0x7f })
}

// validHexID reports whether s is the 8 or 17 lower-case hex digits that follow the prefix of an identifier of EC2.
func validHexID(s string) bool {
	return (len(s) == shortHexDigits || len(s) == longHexDigits) && allBytes(s, isLowerHex)
}

// normalizeHexID accepts an identifier that is a prefix and 8 or 17 hex digits, all in lower case, and writes it as it
// is. AWS writes these identifiers in lower case, so a value with a capital in it is a name that happens to look like
// one: the controller of a load balancer reads "SG-0123abcd" as the name of a security group, which joins no group.
func normalizeHexID(id, prefix string) (string, bool) {
	digits, ok := strings.CutPrefix(id, prefix)
	if !ok || !validHexID(digits) {
		return "", false
	}
	return id, true
}

// normalizeEC2Instance accepts the identifier of an instance, and the provider ID of the node that runs on it as
// Kubernetes writes it, "aws:///<zone>/<id>" or "aws://<zone>/<id>", and writes the identifier. The provider ID of a
// node that is no instance, a Fargate node or a machine of another cloud, is none.
func normalizeEC2Instance(value string) (string, bool) {
	id, ok := cutAWSURL(strings.TrimSpace(value))
	if !ok {
		return "", false
	}
	return normalizeHexID(id, instancePrefix)
}

// normalizeEBSVolume accepts the identifier of a volume, and the identifier of a volume of the in-tree plugin of
// Kubernetes, "aws://<zone>/<id>" or "aws:///<zone>/<id>", and writes the identifier.
func normalizeEBSVolume(value string) (string, bool) {
	id, ok := cutAWSURL(strings.TrimSpace(value))
	if !ok {
		return "", false
	}
	return normalizeHexID(id, volumePrefix)
}

// cutAWSURL takes the zone from the host or the first path segment. A bare identifier is its own value.
func cutAWSURL(value string) (string, bool) {
	rest, isURL := strings.CutPrefix(value, awsURL)
	if !isURL {
		return value, true
	}
	zone, id, found := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	if !found || !validZone(zone) {
		return "", false
	}
	return id, true
}

// validZone accepts a region R (two letters, one or more hyphenated words, then -N, as in us-gov-west-1;
// eusc- may precede the region), an Availability Zone R<letter>, a Local Zone R-<city>-N<letter> or a
// Wavelength Zone R-wlN-<city>-wlz-N. Letters are lower-case ASCII, a city is three letters and N is a
// positive one- or two-digit number without a leading zero. Check the shape, not a list of current regions.
func validZone(s string) bool {
	if len(s) > maxZoneBytes {
		return false
	}
	end := strings.IndexAny(s, "0123456789")
	if end < 0 || s[end] == '0' {
		return false
	}
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	if end > maxRegionBytes || !validLowerRegion(strings.TrimPrefix(s[:end], "eusc-")) {
		return false
	}
	suffix := s[end:]
	if len(suffix) <= 1 {
		return suffix == "" || isLower(suffix[0])
	}
	return suffix[0] == '-' && validZoneExtension(suffix[1:])
}

func validZoneExtension(s string) bool {
	first, rest, _ := strings.Cut(s, "-")
	if len(first) == zoneLocationLen && allBytes(first, isLower) {
		last := len(rest) - 1
		return last > 0 && isLower(rest[last]) && validZoneNumber(rest[:last])
	}
	group, ok := strings.CutPrefix(first, "wl")
	if !ok || !validZoneNumber(group) {
		return false
	}
	city, number, found := strings.Cut(rest, "-wlz-")
	return found && len(city) == zoneLocationLen && allBytes(city, isLower) && validZoneNumber(number)
}

func validZoneNumber(s string) bool {
	return len(s) <= maxRegionDigits && allBytes(s, isDigit) && s[0] != '0'
}

// efsHandle holds the parts of the handle of a volume of the CSI driver of EFS that name a resource.
type efsHandle struct {
	// fileSystem is the file system, as written.
	fileSystem string
	// accessPoint is the access point, as written, and is empty when the handle names none.
	accessPoint string
}

// parseEFSHandle validates the entire CSI handle "<fs-id>[:<path>][:<fsap-id>]" before returning either identifier.
func parseEFSHandle(text string) (efsHandle, bool) {
	fileSystem, rest, _ := strings.Cut(text, ":")
	if _, ok := normalizeHexID(fileSystem, fileSystemPrefix); !ok {
		return efsHandle{}, false
	}
	path, accessPoint, hasAccessPoint := strings.Cut(rest, ":")
	if !validEFSPath(path) {
		return efsHandle{}, false
	}
	if hasAccessPoint {
		if _, ok := normalizeHexID(accessPoint, accessPointPrefix); !ok {
			return efsHandle{}, false
		}
	}
	return efsHandle{fileSystem: fileSystem, accessPoint: accessPoint}, true
}

// validEFSPath reports whether s is the path of a handle: empty, or from the root of the file system, with no control
// character. A path keeps its case.
func validEFSPath(s string) bool {
	return s == "" || s[0] == '/' && allBytes(s, func(c byte) bool { return c >= ' ' && c != 0x7f })
}

// normalizeEFSFileSystem accepts the identifier of a file system, and the handle of a volume of the CSI driver of
// EFS, which names the file system first, and writes the identifier.
func normalizeEFSFileSystem(value string) (string, bool) {
	handle, ok := parseEFSHandle(strings.TrimSpace(value))
	return handle.fileSystem, ok
}

// normalizeEFSAccessPoint accepts the identifier of an access point, and the handle of a volume of the CSI driver of
// EFS that names one, and writes the identifier. A handle that names no access point is none.
func normalizeEFSAccessPoint(value string) (string, bool) {
	text := strings.TrimSpace(value)
	if !strings.Contains(text, ":") {
		return normalizeHexID(text, accessPointPrefix)
	}
	handle, ok := parseEFSHandle(text)
	return handle.accessPoint, ok && handle.accessPoint != ""
}

// normalizeVPCID accepts the identifier of a resource of a VPC: the prefix says which resource it is. Like every
// identifier of AWS it is in lower case, and "SG-0123abcd" is a name.
func normalizeVPCID(value string) (string, bool) {
	id := strings.TrimSpace(value)
	cut := strings.LastIndexByte(id, '-')
	if cut < 0 || !vpcPrefix(id[:cut+1]) || !validHexID(id[cut+1:]) {
		return "", false
	}
	return id, true
}

func vpcPrefix(prefix string) bool {
	switch prefix {
	case "vpc-", "subnet-", "sg-", "sgr-", "eni-", "igw-", "eigw-", "rtb-", "nat-", "acl-", "eipalloc-", "eipassoc-",
		"vpce-", "pcx-", "tgw-", "tgw-attach-", "dopt-", "vgw-", "cgw-", "vpn-":
		return true
	}
	return false
}

// normalizeELBDNS accepts the DNS name of a load balancer, in lower case and with no trailing dot. An Application Load
// Balancer is named "<name>.<region>.elb.amazonaws.com" and a Network Load Balancer
// "<name>.elb.<region>.amazonaws.com"; the partition of China ends in "amazonaws.com.cn". A Classic Load Balancer is
// named as an Application one is, so its name is accepted and refers to a value no resource of a plugin that lists
// only the newer balancers holds. Route 53 writes the alias of a record to a load balancer with "dualstack." before
// the name; the name that follows is the load balancer's, and is what is written. A name that still begins with
// "dualstack." after that is none, so that what is written is accepted as it is.
func normalizeELBDNS(value string) (string, bool) {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
	name = strings.TrimPrefix(name, dualstackPrefix)
	if strings.HasPrefix(name, dualstackPrefix) {
		return "", false
	}
	domain, ok := strings.CutSuffix(name, ".amazonaws.com")
	if !ok {
		if domain, ok = strings.CutSuffix(name, ".amazonaws.com.cn"); !ok {
			return "", false
		}
	}
	balancer, rest, ok := strings.Cut(domain, ".")
	if !ok || !validDNSLabel(balancer) {
		return "", false
	}
	first, second, ok := strings.Cut(rest, ".")
	if !ok {
		return "", false
	}
	switch {
	case second == "elb" && validRegion(first):
	case first == "elb" && validRegion(second):
	default:
		return "", false
	}
	return name, true
}

// validDNSLabel reports whether s is a label of a host name in lower case: letters, digits and hyphens, with no
// hyphen at either end.
func validDNSLabel(s string) bool {
	return len(s) <= maxDNSLabelBytes && allBytes(s, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' }) &&
		s[0] != '-' &&
		s[len(s)-1] != '-'
}
