package azure

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/Asere231/nimbusv2/internal/azure/storage"
)

// A storage account in an Active Directory domain, as ARM has it. What it does is
// in the storage package's domain.go.

// filesIdentity is azureFilesIdentityBasedAuthentication.
type filesIdentity struct {
	DirectoryServiceOptions, DefaultSharePermission string
	ActiveDirectoryProperties                       struct {
		DomainName, NetBiosDomainName, ForestName, DomainGuid, DomainSid, AzureStorageSid string
		SamAccountName, AccountType                                                       string
	}
}

// checkDirectory refuses what would leave every user of the domain outside with
// nothing to say why.
func checkDirectory(props map[string]any) *armError {
	var in filesIdentity
	raw, _ := json.Marshal(props)
	if err := json.Unmarshal(raw, &in); err != nil {
		return &armError{400, "InvalidRequestContent", "azureFilesIdentityBasedAuthentication cannot be read: " + err.Error()}
	}
	bad := func(field, why string) *armError {
		return &armError{400, "InvalidRequestPropertyValue", "azureFilesIdentityBasedAuthentication." + field + " " + why}
	}
	if p := in.DefaultSharePermission; p != "" && !eq(p, "None") && storage.ShareRights[strings.ToLower(p)] == 0 {
		return bad("defaultSharePermission", "is '"+p+"'. It is None, StorageFileDataSmbShareReader, StorageFileDataSmbShareContributor or StorageFileDataSmbShareElevatedContributor.")
	}
	if !eq(in.DirectoryServiceOptions, "AD") {
		return nil
	}
	ad := in.ActiveDirectoryProperties
	for _, f := range []struct{ name, value string }{{"domainName", ad.DomainName}, {"netBiosDomainName", ad.NetBiosDomainName}, {"forestName", ad.ForestName},
		{"domainGuid", ad.DomainGuid}, {"domainSid", ad.DomainSid}, {"azureStorageSid", ad.AzureStorageSid}} {
		if f.value == "" {
			return bad("activeDirectoryProperties."+f.name, "is needed when directoryServiceOptions is AD.")
		}
	}
	if t := ad.AccountType; t != "" && !eq(t, "User") && !eq(t, "Computer") {
		return bad("activeDirectoryProperties.accountType", "is '"+t+"'. It is User or Computer.")
	}
	return nil
}

// kerberosKeyList is an account's kerb1 and kerb2, as listKeys has them for a
// client that asks ($expand=kerb). There are none before they are made.
func kerberosKeyList(keys [2]string, made [4]time.Time) (out []any) {
	for i, k := range keys {
		if k != "" {
			out = append(out, map[string]any{"keyName": [2]string{"kerb1", "kerb2"}[i], "value": k, "permissions": "FULL",
				"creationTime": made[2+i].UTC().Format(time.RFC3339)})
		}
	}
	return out
}
