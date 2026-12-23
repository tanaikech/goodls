package goodls

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"
)

// mime2ext : Convert mimeType to extension directly from map (O(1)).
func mime2ext(mime string) string {
	return mimeVsEx[mime]
}

// downloadFileByAPIKey : Download file using API key.
func (p *Para) downloadFileByAPIKey(file *DriveFile) error {
	u, err := url.Parse(strings.TrimRight(driveAPIBaseURL, "/") + "/files")
	if err != nil {
		return err
	}
	u.Path = path.Join(u.Path, file.Id)
	q := u.Query()
	q.Set("key", p.APIKey)
	if strings.Contains(file.MimeType, "application/vnd.google-apps") {
		u.Path = path.Join(u.Path, "export")
		q.Set("mimeType", file.WebViewLink)
	} else {
		q.Set("alt", "media")
		q.Set("supportsAllDrives", "true") // Support Shared Drives
	}
	u.RawQuery = q.Encode()

	p.WorkDir = file.WebContentLink
	p.Filename = file.Name

	timeOut := func(size int64) int64 {
		if size == 0 {
			switch {
			case size < 100000000:
				return 3600
			case size > 100000000:
				return 0
			}
		}
		return 0
	}(file.Size)
	p.Client = p.getHTTPClient()
	p.Client.Timeout = time.Duration(timeOut) * time.Second

	rkID := file.Id
	rk := file.ResourceKey
	if rk == "" && p.ResourceKey != "" {
		rk = p.ResourceKey
		if p.SearchID != "" {
			rkID = p.SearchID
		}
	}

	res, err := p.fetchWithResourceKey(u.String(), rkID, rk)
	if err != nil {
		return err
	}
	if res.StatusCode != 200 {
		r, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if p.SkipError {
			if !p.MCPMode {
				fmt.Fprintf(os.Stderr, "!! Downloading '%s' (fileId: %s) was skipped by an error. Status code is %d.\n", file.Name, file.Id, res.StatusCode)
			}
			return nil
		}
		return fmt.Errorf("%s", r)
	}
	return p.saveFile(res)
}

// makeFileByCondition : Make file by condition.
func (p *Para) makeFileByCondition(file *DriveFile) error {
	targetPath := filepath.Join(file.WebContentLink, file.Name)

	var remoteTime time.Time
	if file.ModifiedTime != "" {
		if t, err := time.Parse(time.RFC3339, file.ModifiedTime); err == nil {
			remoteTime = t
		}
	}

	resolvedPath, action, err := p.resolveConflict(targetPath, remoteTime)
	if err != nil {
		return err
	}

	if action == "skip" {
		if !p.Disp && !p.MCPMode {
			p.mu.Lock()
			fmt.Fprintf(os.Stderr, "[*] Skipped: '%s' already exists.\n", filepath.Base(targetPath))
			p.mu.Unlock()
		}
		return nil
	}

	file.Name = filepath.Base(resolvedPath)
	file.WebContentLink = filepath.Dir(resolvedPath)
	p.ConflictResolved = true

	return p.downloadFileByAPIKey(file)
}

// makeDir : Make a directory by checking duplication.
func (p *Para) makeDir(folder string) error {
	if err := os.MkdirAll(folder, 0777); err != nil {
		return err
	}
	return nil
}

// chkFile : Check the existence of file and directory in local PC.
func chkFile(name string) bool {
	_, err := os.Stat(name)
	return err == nil
}

// makeDirByCondition : Make directory by condition.
func (p *Para) makeDirByCondition(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("cannot create directory '%s', a file with that name already exists", dir)
	}
	return p.makeDir(dir)
}

// sanitizeZipFilename builds a safe .zip filename from a user-provided filename or folder name.
func sanitizeZipFilename(name string) string {
	s := strings.TrimSpace(name)
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "\\", "_")
	if s == "" || s == "." || s == ".." {
		s = "download"
	}
	if !strings.HasSuffix(strings.ToLower(s), ".zip") {
		s += ".zip"
	}
	return s
}

// createZipFromDir packs all files and directories under srcDir into a zip archive at destPath atomically.
func createZipFromDir(srcDir, destPath string) error {
	tmpZip, err := os.CreateTemp(filepath.Dir(destPath), ".goodls-zip-archive-*.tmp")
	if err != nil {
		return err
	}
	tmpZipPath := tmpZip.Name()
	defer func() {
		if tmpZipPath != "" {
			os.Remove(tmpZipPath)
		}
	}()

	zw := zip.NewWriter(tmpZip)
	walkErr := filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == srcDir {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		zipRel := filepath.ToSlash(rel)

		info, err := d.Info()
		if err != nil {
			return err
		}
		hdr, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		if d.IsDir() {
			hdr.Name = zipRel + "/"
			hdr.Method = zip.Store
			_, err = zw.CreateHeader(hdr)
			return err
		}

		hdr.Name = zipRel
		hdr.Method = zip.Deflate
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(w, f)
		closeErr := f.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if walkErr != nil {
		zw.Close()
		tmpZip.Close()
		return walkErr
	}
	if err := zw.Close(); err != nil {
		tmpZip.Close()
		return err
	}
	if err := tmpZip.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpZipPath, destPath); err != nil {
		return err
	}
	tmpZipPath = ""
	return nil
}

// initDownloadZip downloads a folder's contents into a temporary staging directory and packs them into a single ZIP archive.
func (p *Para) initDownloadZip(fileList *FileListDl) error {
	baseName := p.Filename
	if strings.TrimSpace(baseName) == "" && fileList.SearchedFolder != nil {
		baseName = fileList.SearchedFolder.Name
	}
	zipName := sanitizeZipFilename(baseName)
	zipTargetPath := filepath.Join(p.WorkDir, zipName)

	var remoteTime time.Time
	if fileList.SearchedFolder != nil && fileList.SearchedFolder.ModifiedTime != "" {
		if t, err := time.Parse(time.RFC3339, fileList.SearchedFolder.ModifiedTime); err == nil {
			remoteTime = t
		}
	}

	resolvedPath, action, err := p.resolveConflict(zipTargetPath, remoteTime)
	if err != nil {
		return err
	}
	if action == "skip" {
		if !p.Disp && !p.MCPMode {
			p.mu.Lock()
			fmt.Fprintf(os.Stderr, "[*] Skipped: '%s' already exists.\n", filepath.Base(zipTargetPath))
			p.mu.Unlock()
		}
		return nil
	}

	if err := os.MkdirAll(p.WorkDir, 0755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(p.WorkDir, ".goodls-zip-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	stageP := p.Clone()
	stageP.WorkDir = tmpDir
	stageP.Zip = false
	stageP.ConflictStrategy = "overwrite"
	stageP.JSONOutput = true
	stageP.ResultJSONs = &[]string{}

	if err := stageP.initDownload(fileList); err != nil {
		return err
	}

	if err := createZipFromDir(tmpDir, resolvedPath); err != nil {
		return err
	}

	stat, err := os.Stat(resolvedPath)
	if err != nil {
		return err
	}

	resJSON := fmt.Sprintf("{\"Filename\": %s, \"Type\": \"zip\", \"MimeType\": \"application/zip\", \"FileSize\": %d}", jsonString(filepath.Base(resolvedPath)), stat.Size())
	p.mu.Lock()
	if p.ResultJSONs != nil {
		*p.ResultJSONs = append(*p.ResultJSONs, resJSON)
	}
	if p.Disp && !p.MCPMode && !p.JSONOutput {
		fmt.Println(resJSON)
	}
	p.mu.Unlock()

	return nil
}

// initDownload : Download files concurrently by Drive API using API key.
func (p *Para) initDownload(fileList *FileListDl) error {
	if p.Zip {
		return p.initDownloadZip(fileList)
	}
	if !p.Disp && !p.MCPMode {
		fmt.Fprintf(os.Stderr, "Download files from a folder '%s'.\n", fileList.SearchedFolder.Name)
		fmt.Fprintf(os.Stderr, "There are %d files and %d folders in the folder.\n", fileList.TotalNumberOfFiles, fileList.TotalNumberOfFolders-1)
		fmt.Fprintf(os.Stderr, "Starting download.\n")
	}

	idToName := map[string]interface{}{}
	for i, e := range fileList.FolderTree.Folders {
		idToName[e] = fileList.FolderTree.Names[i]
	}

	type downloadJob struct {
		file *DriveFile
		path string
	}
	var jobs []downloadJob

	// Create directories sequentially to prevent race conditions.
	for _, e := range fileList.FileList {
		targetPath := p.WorkDir
		if p.Notcreatetopdirectory {
			if len(e.FolderTree) > 0 {
				e.FolderTree = append(e.FolderTree[:0], e.FolderTree[1:]...)
			}
		}
		for _, dir := range e.FolderTree {
			targetPath = filepath.Join(targetPath, idToName[dir].(string))
		}
		if targetPath != p.WorkDir {
			if err := p.makeDirByCondition(targetPath); err != nil {
				return err
			}
		}

		for _, file := range e.Files {
			if file.MimeType != "application/vnd.google-apps.script" {
				jobs = append(jobs, downloadJob{file: file, path: targetPath})
			} else {
				if !p.Disp && !p.MCPMode {
					fmt.Fprintf(os.Stderr, "'%s' is a project file. Project file cannot be downloaded using API key.\n", file.Name)
				}
			}
		}
	}

	// Use strict channel semaphore to guarantee concurrency limit across environments
	eg, _ := errgroup.WithContext(context.Background())
	sem := make(chan struct{}, p.Concurrency)

	for _, job := range jobs {
		job := job
		eg.Go(func() error {
			sem <- struct{}{}
			defer func() { <-sem }()

			workerP := p.Clone()
			job.file.WebContentLink = job.path
			workerP.Size = job.file.Size
			return workerP.makeFileByCondition(job.file)
		})
	}

	return eg.Wait()
}

// defFormat : Default download format directly from map.
func defFormat(mime string) string {
	return defaultformat[mime]
}

// extToMime : Convert from extension to mimeType of the file on Local directly from map.
func extToMime(ext string) string {
	return extVsmime[strings.Replace(strings.ToLower(ext), ".", "", 1)]
}

// dupChkFoldersFiles : Check duplication of folder names and filenames.
func (p *Para) dupChkFoldersFiles(fileList *FileListDl) {
	dupChk1 := map[string]bool{}
	cnt1 := 2
	for i, folderName := range fileList.FolderTree.Names {
		if !dupChk1[folderName] {
			dupChk1[folderName] = true
		} else {
			fileList.FolderTree.Names[i] = folderName + "_" + strconv.Itoa(cnt1)
		}
	}
	extt := strings.ToLower(p.Ext)
	for i, list := range fileList.FileList {
		if len(list.Files) > 0 {
			dupChk2 := map[string]bool{}
			cnt2 := 2
			for j, file := range list.Files {
				if !dupChk2[file.Name] {
					dupChk2[file.Name] = true
				} else {
					ext := filepath.Ext(file.Name)
					if ext != "" {
						fileList.FileList[i].Files[j].Name = file.Name[0:len(file.Name)-len(ext)] + "_" + strconv.Itoa(cnt2) + ext
					} else {
						fileList.FileList[i].Files[j].Name = file.Name + "_" + strconv.Itoa(cnt2)
					}
					cnt2++
				}
				mime := defFormat(file.MimeType)
				if extt != "" {
					if mime != "" {
						cmime := func() string {
							if (extt == "txt" || extt == "text") && file.MimeType == "application/vnd.google-apps.spreadsheet" {
								return extToMime("csv")
							} else if extt == "zip" && file.MimeType == "application/vnd.google-apps.presentation" {
								return extToMime("pptx")
							}
							return extToMime(extt)
						}()
						if cmime != "" {
							fileList.FileList[i].Files[j].WebViewLink = cmime
						} else {
							fileList.FileList[i].Files[j].WebViewLink = mime
						}
					}
				} else {
					fileList.FileList[i].Files[j].WebViewLink = mime
				}
				if file.MimeType != "application/vnd.google-apps.script" {
					ext := filepath.Ext(file.Name)
					if ext == "" {
						fileList.FileList[i].Files[j].Name += mime2ext(fileList.FileList[i].Files[j].WebViewLink)
					}
				}
			}
		}
	}
}

// getFilesFromFolder: This method is the main method for downloading all files in a shared folder.
func (p *Para) getFilesFromFolder() error {
	client := p.getHTTPClient()
	fileList, err := getDriveFileList(client, p.APIKey, p.SearchID, p.ResourceKey, p.InputtedMimeType)
	if err != nil {
		return err
	}
	if p.ShowFileInf {
		r, err := json.Marshal(fileList)
		if err != nil {
			return err
		}
		if !p.MCPMode {
			fmt.Printf("%s\n", r)
		}
		return nil
	}
	p.dupChkFoldersFiles(fileList)
	if err := p.initDownload(fileList); err != nil {
		return err
	}
	return nil
}
