package service

func (s *ProvisioningService) SetPublicationName(name string) {
	s.publicationName = name
}

func (s *ProvisioningService) PublicationName() string {
	if s.publicationName == "" {
		return "cdc_watcher_pub"
	}
	return s.publicationName
}
