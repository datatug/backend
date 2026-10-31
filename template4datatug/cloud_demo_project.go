package template4datatug

// CloudDemoProjectFiles returns the separately pinned canonical source used to
// qualify demo-to-cloud copying. The historical GitHub setup template retains
// DemoProjectCommit and its existing proof size contract.
func CloudDemoProjectFiles(folder string) (map[string][]byte, error) {
	if err := ValidateFolder(folder); err != nil {
		return nil, err
	}
	archive, err := readFile("assets/cloud-demo-project-1.tar.gz")
	if err != nil || !hasSHA256(archive, cloudArchiveSHA256) {
		return nil, ErrInvalidTemplate
	}
	manifestBytes, err := readFile("assets/cloud-demo-project-1-manifest.json")
	if err != nil || !hasSHA256(manifestBytes, cloudManifestSHA256) {
		return nil, ErrInvalidTemplate
	}
	return decodePinnedDemoProject(archive, manifestBytes, folder, CloudDemoProjectCommit, maxCloudTemplateFiles, maxCloudTemplateBytes)
}
