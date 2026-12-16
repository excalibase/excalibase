package main

import (
	"fmt"
	"log"
	"strings"
)

// retiredFlags are feature flags that are gone: the feature is on where its settings are given (or always), and setting one to false
// no longer switches it off.
var retiredFlags = []string{
	"FEATURE_MAINTENANCEUPDATES", "FEATURE_CRASHLOOPGUARD",
	"FEATURE_MYSQLPITR",
	"FEATURE_BACKFILL",
	"FEATURE_AUTHOAUTH",
	"FEATURE_AUTHOTP",
	"FEATURE_AUTHUSER",
	"FEATURE_AUTHGUEST",
	"FEATURE_AUTHMFA",
	"FEATURE_SITESSERVER",
	"FEATURE_AUTHHOOKS",
	"FEATURE_DBALLOWLIST",
	"FEATURE_DBGUARD",
	"FEATURE_DBGUARDAUTO",
	"FEATURE_DBREADADDRESS",
	"FEATURE_DBREADROLE",
	"FEATURE_DBHA",
	"FEATURE_DBCOPY",
	"FEATURE_MAJORUPGRADE",
	"FEATURE_SINGLEHOSTBUILDS",
	"FEATURE_APPGITBUILDS",
	"FEATURE_LOGDELETION",
	"FEATURE_S3",
	"FEATURE_SITEPREVIEWS",
	"FEATURE_APPPREVIEWS",
	"FEATURE_FUNCTIONINVOKE",
	"FEATURE_APPIMAGEPIN",
	"FEATURE_SELFHEAL",
	"FEATURE_NETMETER",
	"FEATURE_BEHAVIOURREVIEW",
	"FEATURE_ADMINANALYTICS",
	"FEATURE_ACCESSKEYS",
	"FEATURE_PROJECTSTORESHADOW",
	"FEATURE_ATTACKVIEW",
	"FEATURE_FAILEDRETRY",
	"FEATURE_PROJECTCONTAINERS",
	"FEATURE_APP_DISK_RWOP",
	"FEATURE_TUNNELTEMPLATE",
	"FEATURE_DOCUMENTDBENGINE",
	"FEATURE_DOCUMENTDB_REALTIME",
	"FEATURE_FUNCTIONRUNTIMEDOCKER",
	"FEATURE_APP_DISK_PREPARED_SWITCH",
	"FEATURE_DBISOLATE",
	"FEATURE_APP_BLUE_GREEN",
	"FEATURE_APP_SURGE_BILLING",
	"FEATURE_APP_CANARY",
	"FEATURE_READREPLICAS",
	"FEATURE_DBIPV6",
	"FEATURE_MULTI_DATABASE",
	"FEATURE_QUERYACTIVITY",
	"FEATURE_IAMSHADOW",
	"FEATURE_IAM",
	"FEATURE_IAMENFORCE",
	"FEATURE_ACCOUNTDELETE",
	"FEATURE_HELDBACKUPWRITER",
	"FEATURE_SERVERLESSWARMPOOL",
}

// retiredFlagWarnings names each retired flag that is still set to false, so an
// operator who relied on it learns it is ignored.
func retiredFlagWarnings(getenv func(string) string) []string {
	var warnings []string
	for _, flag := range retiredFlags {
		if strings.EqualFold(strings.TrimSpace(getenv(flag)), "false") {
			warnings = append(warnings, fmt.Sprintf("%s=false is ignored: the flag is gone and the feature is no longer switched by it", flag))
		}
	}
	return warnings
}

// logRetiredFlagWarnings writes the warnings at boot.
func logRetiredFlagWarnings(getenv func(string) string) {
	for _, warning := range retiredFlagWarnings(getenv) {
		log.Println("WARN:", warning)
	}
}
