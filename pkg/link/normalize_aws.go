package link

import "strings"

// Shapes of the identifiers of AWS.
const (
	accountDigits    = 12
	shortHexDigits   = 8
	longHexDigits    = 17
	maxDNSLabelBytes = 63
	maxLogGroupBytes = 512
	maxServiceBytes  = 64
	maxRegionBytes   = 25
	regionPrefixLen  = 2
	regionMinParts   = 3
	maxRegionDigits  = 2
	managedAccount   = "aws"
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
	parts := strings.Split(strings.ToLower(s), "-")
	if len(parts) < regionMinParts || len(parts[0]) != regionPrefixLen || !allBytes(parts[0], isLower) {
		return false
	}
	last := parts[len(parts)-1]
	if len(last) > maxRegionDigits || !allBytes(last, isDigit) {
		return false
	}
	for _, word := range parts[1 : len(parts)-1] {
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

// normalizeHexID accepts an identifier that is a prefix and 8 or 17 hex digits, and writes it in lower case.
func normalizeHexID(value, prefix string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(value))
	digits, ok := strings.CutPrefix(id, prefix)
	if !ok || !validHexID(digits) {
		return "", false
	}
	return id, true
}

func normalizeEC2Instance(value string) (string, bool)   { return normalizeHexID(value, "i-") }
func normalizeEBSVolume(value string) (string, bool)     { return normalizeHexID(value, "vol-") }
func normalizeEFSFileSystem(value string) (string, bool) { return normalizeHexID(value, "fs-") }
func normalizeEFSAccessPoint(value string) (string, bool) {
	return normalizeHexID(value, "fsap-")
}

// normalizeVPCID accepts the identifier of a resource of a VPC: the prefix says which resource it is.
func normalizeVPCID(value string) (string, bool) {
	id := strings.ToLower(strings.TrimSpace(value))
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
// "<name>.elb.<region>.amazonaws.com";
// the partition of China ends in "amazonaws.com.cn". A Classic Load Balancer is named as an Application one is, so
// its name is accepted and refers to a value no resource of a plugin that lists only the newer balancers holds.
func normalizeELBDNS(value string) (string, bool) {
	name := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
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

// normalizeLogsGroup accepts the name of a log group of CloudWatch, which is case sensitive.
func normalizeLogsGroup(value string) (string, bool) {
	name := strings.TrimSpace(value)
	if len(name) > maxLogGroupBytes || !allBytes(name, func(c byte) bool {
		return isAlnum(c) || c == '_' || c == '-' || c == '/' || c == '.' || c == '#'
	}) {
		return "", false
	}
	return name, true
}
