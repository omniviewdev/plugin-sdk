package signals

// Caps of the datasource surface of a provider (Configure). What a host saves is untrusted by the plugin, and what a
// plugin answers is untrusted by the host, so each cap holds in both directions and is read before the list or the text
// that it bounds is allocated (AdmitWire). Every constant of this file has a row in the test of its caps.
const (
	// MaxSettingFields bounds the fields of the settings that a datasource takes, and so the values of a datasource and
	// the issues of a test.
	MaxSettingFields = 32
	// MaxSettingNameBytes bounds the name of a setting.
	MaxSettingNameBytes = 64
	// MaxSettingHelpBytes bounds the help of a setting. Its display name has the cap of one, MaxDisplayBytes.
	MaxSettingHelpBytes = 256
	// MaxSettingChoices bounds the values that a setting of the type choice offers.
	MaxSettingChoices = 32
	// MaxSettingChoiceBytes bounds one of them.
	MaxSettingChoiceBytes = 128
	// MaxSettingValueBytes bounds the value of a setting.
	MaxSettingValueBytes = 2 << 10
	// MaxCredentialSlots bounds the credential slots that a datasource of a connection may use.
	MaxCredentialSlots = 8
	// MaxSlotOrigins bounds the origins that a slot is pinned to.
	MaxSlotOrigins = 16
	// MaxOriginBytes bounds one of them. It is the cap of a claim of the credential package.
	MaxOriginBytes = 512

	// MaxSourceTypes bounds the products that a form offers. The id of one has the cap of the name of a setting, its
	// name that of a display name, its description, and the help and the example of its fields, that of the help of a
	// setting, and its fields and credential slots are at most those of a form.
	MaxSourceTypes = 16
	// MaxSourceTypeKinds bounds the kinds that a product gives.
	MaxSourceTypeKinds = 16
	// MaxIconBytes bounds the name of the icon of a product.
	MaxIconBytes = 64

	// MaxTestChecks bounds the steps of a test, which leaves room for the steps of a later version.
	MaxTestChecks = 8
	// MaxSamplePoints bounds the points of the sample of a test.
	MaxSamplePoints = 60
	// MaxTestChoices bounds the values that a test offers for a field. The value of one has the cap of a choice of a
	// setting, and its name that of a display name.
	MaxTestChoices = 200

	// MaxFoundSourcesSent bounds the sources that a plugin sends of one connection, and that a host takes. It is above
	// MaxFoundSources, so that a host that takes out what a person hid has the next ones to show: it cuts to
	// MaxFoundSources itself, after that. A host built before this cuts the answer to MaxFoundSources as it reads it.
	MaxFoundSourcesSent = readHeadroom * MaxFoundSources
	// MaxFoundIDBytes bounds what a found source is known by: the cap of a display name, which the names that clouds
	// give their objects fit, an ARN among them.
	MaxFoundIDBytes = 256
	// MaxFoundKinds bounds the kinds of object that an answer says were read.
	MaxFoundKinds = 16
	// MaxFoundWhereBytes bounds where in its connection a found source is.
	MaxFoundWhereBytes = 256

	// MaxDatasources bounds the datasources of one connection.
	MaxDatasources = 64
	// MaxDatasourceIDBytes bounds the id of a datasource. Its name has the cap of a display name, MaxDisplayBytes.
	MaxDatasourceIDBytes = 128
	// MaxDatasourceBytes bounds the texts of one datasource.
	MaxDatasourceBytes = 16 << 10
	// MaxDatasourceListBytes bounds the texts of the datasources of one answer together.
	MaxDatasourceListBytes = 256 << 10
	// MaxDroppedValues bounds the count of the values that are dropped from an answer.
	MaxDroppedValues = MaxDatasources * MaxSettingFields

	// MaxDiscoveryValues bounds the label values of one discovery. It is the finite limit of the metric package.
	MaxDiscoveryValues = 100
	// MaxDiscoveryMatchers bounds the exact matchers of one discovery. It is the finite limit of the metric package.
	MaxDiscoveryMatchers = 32
	// MaxMetricNameBytes bounds the name that a source has for a metric.
	MaxMetricNameBytes = 256

	// MaxPreviewFrames bounds the frames of a preview, which reads one recipe for one subject: the series that one
	// subject and signal may have.
	MaxPreviewFrames = MaxSeriesPerSubject
)
