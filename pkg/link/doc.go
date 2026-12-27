// Package link names what two resources of two plugins can have in common, and says how a value of it is compared.
//
// A plugin never names another plugin. Two resources that no relationship of a plugin relates are still one thing when
// both carry a value that identifies it: an ARN, the DNS name of a load balancer, a security group identifier. This
// package is the one place that says what such values are. The host reads the declarations of a plugin, takes the keys
// out of each record, and a history that keeps them joins them when it reads (a link is computed, never written).
//
// # Surface sdk/link@2
//
// The package states one surface. These are its items, and a change to any of them is a change to the surface:
//
//   - The kinds: the names of [Core], each with its [Cardinality], its [Strength] and its normalizer
//     ([Kind.Normalize]). The twenty-two core kinds are aws.arn, aws.account, aws.ec2.instance, aws.ebs.volume,
//     aws.efs.filesystem, aws.efs.accesspoint, aws.vpc.id, aws.elb.dns, aws.profile, ceph.fsid, ceph.host,
//     ceph.pool, ceph.rbd.image, k8s.cluster, dns.name, ip.address, http.origin, x509.spki, oci.repository,
//     oci.digest, git.commit and git.repository.
//   - The kinds a plugin adds under its own name: [KindSpec] and its [Form]s, [NewKind].
//   - The declarations: [KeyField] of a resource type, with its [KeyCondition], [ConnectionKey] of a connection,
//     [Declarations] and [Validate].
//   - The reading of the keys of a record: [Extractor], [Key] and [Drop].
//   - The reading of an identifier a person typed: [ParseIdentifier].
//   - The keys a connection holds from its own configuration, before it connects: [ValidateConnectionKeys], and
//     [SPKIDigests], the one function that writes the public key of a certificate as a value of x509.spki.
//   - The rules the SDK itself names: [PairRules].
//   - The bounds: [MaxKeyFieldsPerType], [MaxKeysPerResource], [MaxKeyValueBytes], [MaxConnectionKeys],
//     [MaxSPKIBundleBytes], [MaxKindSpecs], [MaxPathBytes], [MaxConditionValues] and [MaxConditionValueBytes].
//
// Version 2 removed the kind of the log groups of CloudWatch, which joined the groups of two accounts that share a
// name: a log group is held and referred to by its ARN. It also narrowed the identifiers of AWS to lower case (see
// Forms), and added [KeyCondition] and the forms that a body carries.
//
// The surface is registered with the compatibility checker when the checker has a surface table to register it in.
//
// # Kinds
//
// A kind says what a value is and how to compare it. Its cardinality says how a match behaves: an [Exclusive] kind
// names one real thing, so two resources that hold the same value of it are that thing seen twice; a [Shared] kind
// may be held by many resources, so it only joins a resource that refers to a value to the resources that hold it.
// Its strength says how sure a match is: a [Weak] match is evidence, and a view shows it as "probably".
//
// A kind may be sensitive: its values are then stored as a keyed hash, matched and never returned. No core kind is
// sensitive. A plugin kind is never sensitive: only the host says that a kind is, with [NewSensitiveKind], so a plugin
// cannot make a value of its own disappear from a view.
//
// A kind whose name begins with "@" does not exist: the history keeps that prefix for what it stores of a reference.
//
// # Declarations
//
// A resource type declares the keys of its records with [KeyField]: a path into the body of the record, the kind of
// the value there, and, for a reference, the relationship the reference has. A field that holds a list in one text,
// such as the comma list of an annotation, names the separator. A resource holds a key when its value identifies the
// resource, and refers to one when it names another thing, which is the case of every field that sets a relationship.
//
// A connection declares what identifies the target it reaches with [ConnectionKey]: the cluster, the account.
// Declarations travel in the catalog a host already admits, to a host that announced the feature that reads them
// (resourcev2.FeatureLinkKeys); a host that predates them is sent none.
//
// A connection also holds keys that its plugin reads from its own configuration, without a call to the target:
// types.Connection.Keys, such as the origin and the certificate authority of the API server of a cluster, or the
// account of a cloud profile. They are listed with the connection, so they are known while it is not connected, and
// the keys of the catalog come in addition once it is. Only core kinds may be listed, at most [MaxConnectionKeys],
// each with a value its kind accepts and no two alike: [ValidateConnectionKeys] says which, and the metadata checks of
// the resource transport call it, on encode and on decode. They are sent only to a host that announced
// resourcev2.FeatureConnectionKeys. A certificate authority is held as the public keys of its certificates, which
// [SPKIDigests] writes as values of x509.spki: every plugin hashes a certificate that way and no other, because two
// hashes that differ link nothing and say nothing of why. The pair rule ([PairRules]) joins a connection and the
// cluster it reaches only when the authority and the origin both match; a cluster whose configuration skips the
// verification of TLS states no authority, and the pair rule links it to no cluster.
//
// Paths are read with the syntax of github.com/tidwall/gjson, which is how the host reads the field paths of its
// relationship descriptors. [ValidPath] says which part of it a key may use. [Extractor] is the one reader of the
// declarations, in the host and in a plugin's tests alike.
//
// A field may declare a condition, [KeyField].When: it is read only for a record whose body has, at a path, a text that
// is one of a few, or begins with one of them. A Service of a cluster holds the security groups of a load balancer
// only when its type is LoadBalancer, and a volume is the volume of one kind or of another by the driver that serves
// it. A record that does not meet the condition gives no key of the field and drops nothing: a value that is not read
// is not one that its kind refuses. A condition reads one text, so its path has no "#".
//
// # Forms
//
// A kind reads the forms that a body carries, and writes the value as every holder of the kind writes it, so that
// search, extraction and agents compare one way. The identifiers of AWS are the forms that need it:
//
//   - aws.ec2.instance reads the provider ID of a node of Kubernetes, "aws:///<zone>/<id>" and "aws://<zone>/<id>".
//   - aws.ebs.volume reads the identifier of an in-tree volume, "aws:///<zone>/<id>" and "aws://<zone>/<id>".
//   - aws.efs.filesystem reads the handle of a volume of the CSI driver of EFS, "<fs-id>[:<path>][:<fsap-id>]", as the
//     file system it names; aws.efs.accesspoint reads the handle that names an access point as that access point, and
//     refuses one that names none. Both refuse the whole handle if either identifier is malformed.
//   - aws.elb.dns reads the alias that Route 53 writes for a load balancer, "dualstack.<name>", as the name.
//
// The kinds of those identifiers, aws.ec2.instance, aws.ebs.volume, aws.efs.filesystem, aws.efs.accesspoint and
// aws.vpc.id, refuse a value that is not in lower case: AWS writes its identifiers in lower case, and the controller of
// a load balancer reads "SG-0123abcd" as the name of a security group, which is no identifier and joins no group. A DNS
// name is compared without its case, so aws.elb.dns still writes the name of a load balancer in lower case.
//
// git.commit reads the full object id of a commit, 40 hex digits, plain or as Flux writes a revision, "sha1:<id>" and
// "<ref>@sha1:<id>". It refuses an abbreviated id, so the version of a chart or the tag of a release that a field of
// revisions holds instead is no commit. A commit is the same commit in a fork, so the kind says nothing of the
// repository.
//
// git.repository reads the URL of a Git repository in the forms of Git, of Flux, of Argo CD and of a Terraform module
// source, and writes "host/path". The path keeps its case except on github.com, gitlab.com and bitbucket.org, and
// nothing of a user or a password is written.
//
// ceph.fsid reads the identifier of a Ceph cluster, its fsid, a UUID. The other Ceph kinds write "<fsid>/<name>", so
// that a pool "rbd" or a host "pve1" of two clusters are two values. They are written by what both sides know. A
// plugin that reads the Proxmox VE storage configuration knows names and not identifiers, and a Ceph plugin knows both,
// so the kinds use the names that Proxmox VE has:
//
//   - ceph.pool is "<fsid>/<pool name>". The name keeps its case. A pool has a numeric id that never changes and is
//     never reused, but the storage configuration of Proxmox VE holds the name ("pool" of an rbd storage), so
//     only the name lets it hold or refer to the key. A pool that is renamed ("ceph osd pool rename") is a new value:
//     the storage that names the old name then points at no pool, which is true.
//   - ceph.rbd.image is "<fsid>/<pool>/<image>", or "<fsid>/<pool>/<namespace>/<image>" for an image in a namespace
//     (the default namespace has no segment). Proxmox VE knows the pool and the namespace from the storage and the
//     image from the volume name ("vm-100-disk-0"), and does not know the id of the image (the "id" of "rbd info"),
//     which survives a rename. A name never holds "/" or "@", so the parts are unambiguous. An image that is renamed
//     is a new value. The image is the part of the volume name of Proxmox VE after the last "/": a linked clone is the
//     volume "base-9000-disk-0/vm-101-disk-0" and its key is "<fsid>/<pool>/vm-101-disk-0". The key
//     "<fsid>/<pool>/base-9000-disk-0/vm-101-disk-0" is another thing, an image in the namespace "base-9000-disk-0",
//     and the kind cannot tell the two apart, so a plugin that writes the volume name whole links no image. The
//     "base-.../" part names the parent, which a link to it would hold.
//   - ceph.host is "<fsid>/<host>", where host is one label of a host name in lower case, as "hostname -s" writes it. A
//     CRUSH host bucket takes that name by default (crush_location), and Proxmox VE names a node after its host name.
//     A name with dots is refused, never cut at the first dot, so a bucket named by a fully qualified name has no key.
//
// These kinds never trim a name, and refuse one with a space at either end, in any position: "vm-1" and "vm-1 " are
// never one key, also with U+00A0, U+0085, U+2003 and U+3000. (A key field with a separator trims each item before its
// kind reads it, as for every kind.) No space comes between the fsid and the "/"; only a lone ceph.fsid loses the space
// around it, as every UUID does. The nil UUID and the maximum UUID are no fsid. Invisible characters inside a name,
// such as U+200B, stay exact matches, for Ceph permits them.
//
// Who holds and who refers. The Ceph plugin holds ceph.fsid on its connection and its cluster record, and ceph.host,
// ceph.pool and ceph.rbd.image on its hosts, pools and images. Proxmox VE refers to them (with a relationship) from a
// node, a storage and a guest disk, and holds none of the four. A record that holds ceph.fsid would be one thing with
// the Ceph cluster, so the cluster record of Proxmox VE refers to it. A [ConnectionKey] has no relationship and is
// always held, so a Proxmox VE connection never lists ceph.fsid.
// A storage names its pool by its "pool" option, which a storage of type rbd may omit (the pool is then
// "rbd"); a cephfs storage has no pool option, so it makes no ceph.pool key. An external cluster has "monhost" in
// storage.cfg and no fsid: its author obtains the fsid or writes no key. A connection that lists one malformed key
// makes the whole list of connections fail, as for every kind ([ValidateConnectionKeys]).
//
// A key of a core kind that a reader of an earlier SDK does not have is not sent to it
// (pkg/resource/v2/plugin), since it would refuse the whole catalog or list of connections.
//
// # Bounds
//
// A type declares at most [MaxKeyFieldsPerType] keys. A record carries at most [MaxKeysPerResource] values, each of
// at most [MaxKeyValueBytes] bytes: these are the bounds of the history that joins them. A value that does not fit,
// or that its kind does not accept, is dropped, and [Extractor] reports it by kind.
package link
