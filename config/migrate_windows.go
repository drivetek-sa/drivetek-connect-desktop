package config

// MigrateSystemNames renames what an earlier version of the manager service
// saved under the old names: the machine config pangolin.json in
// %ProgramData%\DrivetekConnect becomes drivetek-connect.json, and the logs
// drivetek-connect.log. The service runs it before it opens its log.
func MigrateSystemNames() MigrationNotes {
	var notes MigrationNotes
	renameLegacyFile(GetProgramDataDir(), legacyConfigFileName, ConfigFileName, &notes)
	migrateLogFiles(GetLogDir(), &notes)
	return notes
}

// MigrateUserNames renames the user's pangolin.json in
// %LOCALAPPDATA%\DrivetekConnect to drivetek-connect.json. The UI runs it at
// start.
func MigrateUserNames() MigrationNotes {
	var notes MigrationNotes
	renameLegacyFile(UserDataDir(), legacyConfigFileName, ConfigFileName, &notes)
	return notes
}
