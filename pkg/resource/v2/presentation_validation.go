package resourcev2

// ValidateResourceDefinition bounds and admits presentation metadata before
// transport serialization. Extractors never confer identity or access.
func ValidateResourceDefinition(v ResourceDefinition) error {
	if err := admission(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for i := range v.ColumnDefs {
		column := &v.ColumnDefs[i]
		if err := text(column.ID, true); err != nil {
			return err
		}
		if seen[column.ID] {
			return invalid("duplicate presentation column")
		}
		seen[column.ID] = true
		if column.Width < 0 {
			return invalid("negative presentation column width")
		}
		if column.ResourceLink != nil {
			if err := validateResourceLink(*column.ResourceLink); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateResourceLink(v ResourceLink) error {
	if err := text(v.IDAccessor, true); err != nil {
		return err
	}
	if err := validateResourceLinkType(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, extractor := range v.ScopeAccessors {
		if err := validateScopeExtractor(extractor); err != nil {
			return err
		}
		if seen[extractor.Dimension] {
			return invalid("duplicate resource link scope dimension")
		}
		seen[extractor.Dimension] = true
	}
	return nil
}

func validateResourceLinkType(v ResourceLink) error {
	if v.Type != "" {
		if v.TypeAccessor != "" || len(v.TypeMap) != 0 {
			return invalid("resource link has conflicting type selectors")
		}
		return nil
	}
	if v.TypeAccessor == "" || len(v.TypeMap) == 0 {
		return invalid("resource link lacks explicit type mapping")
	}
	for native, canonical := range v.TypeMap {
		if err := text(native, true); err != nil {
			return err
		}
		if err := text(canonical, true); err != nil {
			return err
		}
	}
	return nil
}

// ValidateResourceGroups rejects duplicate groups and repeated resource types within each group.
func ValidateResourceGroups(v []ResourceGroup) error {
	if err := admission(v); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, group := range v {
		if err := text(group.ID, true); err != nil {
			return err
		}
		if seen[group.ID] {
			return invalid("duplicate resource group")
		}
		seen[group.ID] = true
		types := map[string]bool{}
		for _, id := range group.Resources {
			if err := text(id, true); err != nil {
				return err
			}
			if types[id] {
				return invalid("duplicate group resource type")
			}
			types[id] = true
		}
	}
	return nil
}
