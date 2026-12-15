// Package link names what two resources of two plugins can have in common, and says how a value of it is compared.
//
// A plugin never names another plugin. Two resources that no relationship of a plugin relates are still one thing when
// both carry a value that identifies it: an ARN, the DNS name of a load balancer, a security group identifier. This
// package is the one place that says what such values are. The host reads the declarations of a plugin, takes the keys
// out of each record, and a history that keeps them joins them when it reads (a link is computed, never written).
//
// # Surface sdk/link@1
//
// The package states one surface. These are its items, and a change to any of them is a change to the surface:
//
//   - The kinds: the names of [Core], each with its [Cardinality], its [Strength] and its normalizer
//     ([Kind.Normalize]). The seventeen core kinds are aws.arn, aws.account, aws.ec2.instance, aws.ebs.volume,
//     aws.efs.filesystem, aws.efs.accesspoint, aws.vpc.id, aws.elb.dns, aws.logs.group, aws.profile, k8s.cluster,
//     dns.name, ip.address, http.origin, x509.spki, oci.repository and oci.digest.
//   - The kinds a plugin adds under its own name: [KindSpec] and its [Form]s, [NewKind].
//   - The declarations: [KeyField] of a resource type, [ConnectionKey] of a connection, [Declarations] and [Validate].
//   - The reading of the keys of a record: [Extractor], [Key] and [Drop].
//   - The reading of an identifier a person typed: [ParseIdentifier].
//   - The rules the SDK itself names: [PairRules].
//   - The bounds: [MaxKeyFieldsPerType], [MaxKeysPerResource], [MaxKeyValueBytes], [MaxConnectionKeys],
//     [MaxKindSpecs] and [MaxPathBytes].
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
// Paths are read with the syntax of github.com/tidwall/gjson, which is how the host reads the field paths of its
// relationship descriptors. [ValidPath] says which part of it a key may use. [Extractor] is the one reader of the
// declarations, in the host and in a plugin's tests alike.
//
// # Bounds
//
// A type declares at most [MaxKeyFieldsPerType] keys. A record carries at most [MaxKeysPerResource] values, each of
// at most [MaxKeyValueBytes] bytes: these are the bounds of the history that joins them. A value that does not fit,
// or that its kind does not accept, is dropped, and [Extractor] reports it by kind.
package link
