package state

import "os"

type AtomicTempFileForTest = atomicTempFile

func WriteFileAtomicForTest(path string, data []byte, perm os.FileMode, create func(string, string) (file atomicTempFile, err error)) error {
	return writeFileAtomic(path, data, perm, create)
}

func MigrationHooksForTest(m *SessionPathMigrator, lstat func(string) (os.FileInfo, error), rename func(string, string) error, readDir func(string) ([]os.DirEntry, error)) {
	m.lstat = lstat
	m.rename = rename
	m.readDir = readDir
}
