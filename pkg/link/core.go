package link

// coreKinds is the table of the core kinds, in the order of their names. A test keeps it so.
//
//nolint:gochecknoglobals // Immutable table of the core kinds, built once rather than per lookup.
var coreKinds = [...]Kind{
	{Name: KindAWSAccount, Cardinality: Exclusive, Strength: Strong, normalize: normalizeAccount},
	{Name: KindAWSARN, Cardinality: Exclusive, Strength: Strong, normalize: normalizeARN},
	{Name: KindAWSEBSVolume, Cardinality: Exclusive, Strength: Strong, normalize: normalizeEBSVolume},
	{Name: KindAWSEC2Instance, Cardinality: Exclusive, Strength: Strong, normalize: normalizeEC2Instance},
	{Name: KindAWSEFSAccessPoint, Cardinality: Exclusive, Strength: Strong, normalize: normalizeEFSAccessPoint},
	{Name: KindAWSEFSFileSystem, Cardinality: Exclusive, Strength: Strong, normalize: normalizeEFSFileSystem},
	{Name: KindAWSELBDNS, Cardinality: Exclusive, Strength: Strong, normalize: normalizeELBDNS},
	{Name: KindAWSProfile, Cardinality: Shared, Strength: Weak, normalize: normalizeProfile},
	{Name: KindAWSVPCID, Cardinality: Exclusive, Strength: Strong, normalize: normalizeVPCID},
	{Name: KindCephFSID, Cardinality: Exclusive, Strength: Strong, normalize: normalizeCephFSID},
	{Name: KindCephHost, Cardinality: Exclusive, Strength: Strong, normalize: normalizeCephHost},
	{Name: KindCephPool, Cardinality: Exclusive, Strength: Strong, normalize: normalizeCephPool},
	{Name: KindCephRBDImage, Cardinality: Exclusive, Strength: Strong, normalize: normalizeRBDImage},
	{Name: KindDNSName, Cardinality: Shared, Strength: Weak, normalize: normalizeDNS},
	{Name: KindGitCommit, Cardinality: Shared, Strength: Strong, normalize: normalizeGitCommit},
	{Name: KindGitRepository, Cardinality: Shared, Strength: Strong, normalize: normalizeGitRepository},
	{Name: KindHTTPOrigin, Cardinality: Shared, Strength: Strong, normalize: normalizeOrigin},
	{Name: KindIPAddress, Cardinality: Shared, Strength: Weak, normalize: normalizeIP},
	{Name: KindK8sCluster, Cardinality: Exclusive, Strength: Strong, normalize: normalizeUUID},
	{Name: KindOCIDigest, Cardinality: Shared, Strength: Strong, normalize: normalizeOCIDigest},
	{Name: KindOCIRepository, Cardinality: Shared, Strength: Strong, normalize: normalizeOCIRepository, loose: true},
	{Name: KindX509SPKI, Cardinality: Shared, Strength: Strong, normalize: normalizeSPKI},
}

// coreTable is the table of the core kinds.
//
//nolint:gochecknoglobals // Immutable table over coreKinds, shared by every reader.
var coreTable = Table{kinds: coreKinds[:]}
