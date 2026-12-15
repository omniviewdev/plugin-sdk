package link

import "strings"

// Shapes of the references of images.
const (
	maxImageBytes  = 1024
	digestHexBytes = 64
	dockerHub      = "docker.io"
	digestPrefix   = "sha256:"
)

// imageReference is the parts of a reference to an image that a key keeps.
type imageReference struct {
	// repository is the registry and the path of the image, in lower case, with the registry written out: an image
	// of the public registry is "docker.io/library/nginx" and not "nginx".
	repository string
	// digest is "sha256:" and 64 lower-case hex digits, or empty when the reference names no digest.
	digest string
}

// normalizeOCIRepository accepts a reference to an image, in the forms that a manifest and a status carry: a name with
// or without its registry, its tag and its digest, with the scheme a runtime puts before an image ID. It writes the
// repository the reference is of, and nothing of the tag or the digest, so that every tag of an image has one value.
func normalizeOCIRepository(value string) (string, bool) {
	ref, ok := parseImageReference(value)
	if !ok || ref.repository == "" {
		return "", false
	}
	return ref.repository, true
}

// normalizeOCIDigest accepts a digest, "sha256:" and 64 hex digits, or a reference to an image that names one, as
// an image ID does, and writes the digest in lower case.
func normalizeOCIDigest(value string) (string, bool) {
	ref, ok := parseImageReference(value)
	if !ok || ref.digest == "" {
		return "", false
	}
	return ref.digest, true
}

// parseImageReference splits a reference to an image into its repository and its digest. The digest alone is a
// reference with no repository.
func parseImageReference(value string) (imageReference, bool) {
	text := strings.TrimSpace(value)
	if text == "" || len(text) > maxImageBytes {
		return imageReference{}, false
	}
	if _, rest, found := strings.Cut(text, "://"); found {
		text = rest
	}
	var ref imageReference
	if at := strings.IndexByte(text, '@'); at >= 0 {
		digest, ok := normalizeDigest(text[at+1:])
		if !ok {
			return imageReference{}, false
		}
		ref.digest, text = digest, text[:at]
	} else if strings.HasPrefix(strings.ToLower(text), digestPrefix) {
		digest, ok := normalizeDigest(text)
		return imageReference{repository: "", digest: digest}, ok
	}
	if text == "" {
		return ref, true
	}
	repository, ok := normalizeRepository(text)
	if !ok {
		return imageReference{}, false
	}
	ref.repository = repository
	return ref, true
}

// normalizeDigest accepts "sha256:" and 64 hex digits, in either case.
func normalizeDigest(text string) (string, bool) {
	digest := strings.ToLower(text)
	hexDigits, ok := strings.CutPrefix(digest, digestPrefix)
	if !ok || len(hexDigits) != digestHexBytes || !allBytes(hexDigits, isLowerHex) {
		return "", false
	}
	return digest, true
}

// normalizeRepository writes the repository of a reference with no digest: the tag is dropped, and a name with no
// registry is a name of the public one.
func normalizeRepository(text string) (string, bool) {
	name := strings.ToLower(text)
	if colon := strings.LastIndexByte(name, ':'); colon > strings.LastIndexByte(name, '/') {
		name = name[:colon]
	}
	registry, path, hasRegistry := strings.Cut(name, "/")
	if !hasRegistry || !strings.ContainsAny(registry, ".:") && registry != "localhost" {
		registry, path = dockerHub, name
		if !strings.Contains(name, "/") {
			path = "library/" + name
		}
	}
	switch registry {
	case "index.docker.io", "registry-1.docker.io":
		registry = dockerHub
	}
	if !validRegistry(registry) || !validRepositoryPath(path) {
		return "", false
	}
	return registry + "/" + path, true
}

// validRegistry reports whether s is the host of a registry, with a port when it has one.
func validRegistry(s string) bool {
	host, port, hasPort := strings.Cut(s, ":")
	if hasPort && !allBytes(port, isDigit) {
		return false
	}
	return allBytes(host, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' || c == '.' })
}

// validRepositoryPath reports whether s is the path of a repository: components of lower-case letters and digits,
// joined by a dot, an underscore, two underscores or hyphens.
func validRepositoryPath(s string) bool {
	for _, component := range strings.Split(s, "/") {
		if !allBytes(
			component,
			func(c byte) bool { return isLower(c) || isDigit(c) || c == '.' || c == '_' || c == '-' },
		) ||
			!isLower(component[0]) && !isDigit(component[0]) {
			return false
		}
	}
	return true
}
