package command

// ShellGroupID identifies a stable group in the shell context menu.
type ShellGroupID string

const (
	ShellGroupOpenTest     ShellGroupID = "openTest"
	ShellGroupExtract      ShellGroupID = "extract"
	ShellGroupAddShare     ShellGroupID = "addShare"
	ShellGroupVerify       ShellGroupID = "verify"
	ShellGroupLegacyExtras ShellGroupID = "legacyExtras"
)

// ShellSelection is the closed set of lightweight selection predicates the
// native shell tables may apply before the application re-resolves the command.
type ShellSelection string

const (
	ShellSelectionAny               ShellSelection = "any"
	ShellSelectionAllArchives       ShellSelection = "allArchives"
	ShellSelectionSingleArchive     ShellSelection = "singleArchive"
	ShellSelectionSingleRegularFile ShellSelection = "singleRegularFile"
)

// ShellLabelArgument names the single bounded placeholder substitution allowed
// in a shell command label template.
type ShellLabelArgument string

const (
	ShellLabelArgumentNone          ShellLabelArgument = "none"
	ShellLabelArgumentArchiveBase   ShellLabelArgument = "archiveBase"
	ShellLabelArgumentSelectionBase ShellLabelArgument = "selectionBase"
)

// ShellParamKind is the closed parameter schema for a shell command.
type ShellParamKind string

const (
	ShellParamNone     ShellParamKind = "none"
	ShellParamOpenType ShellParamKind = "openType"
)

// ShellGroup is the static shell menu group metadata. Labels are UI-owned and
// joined by the generator; this package keeps only ordering and separators.
type ShellGroup struct {
	ID              ShellGroupID
	Order           int
	SeparatorBefore bool
}

// ShellCommand is the static shell metadata for one allowlisted command. It
// is presentation/selection metadata, not an authorization: the application
// still resolves the full command through Registry.Resolve, Plan and its gates.
type ShellCommand struct {
	ID            ID
	Group         ShellGroupID
	Order         int
	LegacyOnly    bool
	Params        ShellParamKind
	Selection     ShellSelection
	LabelArgument ShellLabelArgument
}

var shellGroups = []ShellGroup{
	{ID: ShellGroupOpenTest, Order: 1},
	{ID: ShellGroupExtract, Order: 2, SeparatorBefore: true},
	{ID: ShellGroupAddShare, Order: 3, SeparatorBefore: true},
	{ID: ShellGroupVerify, Order: 4, SeparatorBefore: true},
	{ID: ShellGroupLegacyExtras, Order: 5, SeparatorBefore: true},
}

var shellCommands = []ShellCommand{
	{ID: IDArchiveOpen, Group: ShellGroupOpenTest, Order: 1, Selection: ShellSelectionAny},
	{ID: IDArchiveTest, Group: ShellGroupOpenTest, Order: 2, Selection: ShellSelectionAllArchives},

	{ID: IDArchiveExtract, Group: ShellGroupExtract, Order: 3, Selection: ShellSelectionAllArchives},
	{ID: IDArchiveExtractHere, Group: ShellGroupExtract, Order: 4, Selection: ShellSelectionSingleArchive},
	{ID: IDArchiveExtractSmart, Group: ShellGroupExtract, Order: 5, Selection: ShellSelectionAllArchives},
	{ID: IDArchiveExtractTo, Group: ShellGroupExtract, Order: 6, Selection: ShellSelectionAllArchives, LabelArgument: ShellLabelArgumentArchiveBase},

	{ID: IDArchiveCreate, Group: ShellGroupAddShare, Order: 7, Selection: ShellSelectionAny},
	{ID: IDArchiveCreate7z, Group: ShellGroupAddShare, Order: 8, Selection: ShellSelectionAny, LabelArgument: ShellLabelArgumentSelectionBase},
	{ID: IDArchiveCreateZip, Group: ShellGroupAddShare, Order: 9, Selection: ShellSelectionAny, LabelArgument: ShellLabelArgumentSelectionBase},
	{ID: IDArchiveCreateAndShare, Group: ShellGroupAddShare, Order: 10, Selection: ShellSelectionAny},
	{ID: IDArchiveCreate7zAndShare, Group: ShellGroupAddShare, Order: 11, Selection: ShellSelectionAny, LabelArgument: ShellLabelArgumentSelectionBase},
	{ID: IDArchiveCreateZipAndShare, Group: ShellGroupAddShare, Order: 12, Selection: ShellSelectionAny, LabelArgument: ShellLabelArgumentSelectionBase},

	{ID: IDArchiveHashCRC32, Group: ShellGroupVerify, Order: 13, Selection: ShellSelectionAny},
	{ID: IDArchiveHashCRC64, Group: ShellGroupVerify, Order: 14, Selection: ShellSelectionAny},
	{ID: IDArchiveHashSHA1, Group: ShellGroupVerify, Order: 15, Selection: ShellSelectionAny},
	{ID: IDArchiveHashSHA256, Group: ShellGroupVerify, Order: 16, Selection: ShellSelectionAny},
	{ID: IDArchiveHashAll, Group: ShellGroupVerify, Order: 17, Selection: ShellSelectionAny},

	{ID: IDArchiveOpenWith, Group: ShellGroupLegacyExtras, Order: 18, LegacyOnly: true, Params: ShellParamOpenType, Selection: ShellSelectionSingleArchive},
	{ID: IDArchiveHashSHA256ToFile, Group: ShellGroupLegacyExtras, Order: 19, LegacyOnly: true, Selection: ShellSelectionSingleRegularFile},
	{ID: IDArchiveTestChecksum, Group: ShellGroupLegacyExtras, Order: 20, LegacyOnly: true, Selection: ShellSelectionSingleRegularFile},
}

// ShellGroups returns the shell groups in menu order.
func ShellGroups() []ShellGroup {
	out := make([]ShellGroup, len(shellGroups))
	copy(out, shellGroups)
	return out
}

// ShellCommands returns the 20 shell command metadata records in menu order.
func ShellCommands() []ShellCommand {
	out := make([]ShellCommand, len(shellCommands))
	for i, record := range shellCommands {
		out[i] = normalizeShellCommand(record)
	}
	return out
}

// ShellCommandByID returns one shell command metadata record by its stable ID.
func ShellCommandByID(id ID) (ShellCommand, bool) {
	for _, record := range shellCommands {
		if record.ID == id {
			return normalizeShellCommand(record), true
		}
	}
	return ShellCommand{}, false
}

func normalizeShellCommand(record ShellCommand) ShellCommand {
	if record.Params == "" {
		record.Params = ShellParamNone
	}
	if record.LabelArgument == "" {
		record.LabelArgument = ShellLabelArgumentNone
	}
	return record
}
