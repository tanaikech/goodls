package goodls

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

var driveAPIBaseURL = "https://www.googleapis.com/drive/v3"

const (
	driveResourceKeysHeader = "X-Goog-Drive-Resource-Keys"

	driveFileInfFields    = "createdTime,id,md5Checksum,mimeType,modifiedTime,name,owners,parents,resourceKey,shared,size,webContentLink,webViewLink"
	driveFolderMetaFields = "createdTime,id,mimeType,modifiedTime,name,owners,parents,resourceKey,shared,webContentLink,webViewLink,driveId"
	driveFolderListFields = "files(id,mimeType,name,parents,resourceKey,size),nextPageToken"
	driveListDefFields    = "files(createdTime,description,id,mimeType,modifiedTime,name,owners,parents,permissions,resourceKey,shared,size,webContentLink,webViewLink),nextPageToken"
)

// setResourceKeyHeader attaches the X-Goog-Drive-Resource-Keys header when both id and resourceKey are non-empty.
func setResourceKeyHeader(req *http.Request, id, resourceKey string) {
	if id != "" && resourceKey != "" {
		req.Header.Set(driveResourceKeysHeader, id+"/"+resourceKey)
	}
}

func escapeDriveQueryLiteral(s string) string {
	return strings.ReplaceAll(s, "'", `\'`)
}

// buildMimeTypeQuery builds the Drive v3 query clause for filtering by MIME types,
// supporting wildcard patterns ending in "/*" via `mimeType contains '<prefix>/'`.
func buildMimeTypeQuery(mimeTypes []string) string {
	var clauses []string
	for _, raw := range mimeTypes {
		e := strings.TrimSpace(raw)
		if e == "" {
			continue
		}
		if strings.HasSuffix(e, "/*") {
			prefix := strings.TrimSuffix(e, "*")
			clauses = append(clauses, "mimeType contains '"+escapeDriveQueryLiteral(prefix)+"'")
		} else {
			clauses = append(clauses, "mimeType='"+escapeDriveQueryLiteral(e)+"'")
		}
	}
	if len(clauses) == 0 {
		return ""
	}
	return " and (" + strings.Join(clauses, " or ") + ")"
}

// DriveFile represents a Google Drive v3 File resource.
type DriveFile struct {
	CreatedTime    string             `json:"createdTime,omitempty"`
	Description    string             `json:"description,omitempty"`
	DriveId        string             `json:"driveId,omitempty"`
	Id             string             `json:"id,omitempty"`
	Md5Checksum    string             `json:"md5Checksum,omitempty"`
	MimeType       string             `json:"mimeType,omitempty"`
	ModifiedTime   string             `json:"modifiedTime,omitempty"`
	Name           string             `json:"name,omitempty"`
	Owners         []*DriveUser       `json:"owners,omitempty"`
	Parents        []string           `json:"parents,omitempty"`
	Permissions    []*DrivePermission `json:"permissions,omitempty"`
	ResourceKey    string             `json:"resourceKey,omitempty"`
	Shared         bool               `json:"shared,omitempty"`
	Size           int64              `json:"size,omitempty,string"`
	WebContentLink string             `json:"webContentLink,omitempty"`
	WebViewLink    string             `json:"webViewLink,omitempty"`
}

// DriveUser represents a Google Drive v3 User resource.
type DriveUser struct {
	DisplayName  string `json:"displayName,omitempty"`
	EmailAddress string `json:"emailAddress,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Me           bool   `json:"me,omitempty"`
	PermissionId string `json:"permissionId,omitempty"`
	PhotoLink    string `json:"photoLink,omitempty"`
}

// DrivePermission represents a Google Drive v3 Permission resource.
type DrivePermission struct {
	AllowFileDiscovery         bool                               `json:"allowFileDiscovery,omitempty"`
	Deleted                    bool                               `json:"deleted,omitempty"`
	DisplayName                string                             `json:"displayName,omitempty"`
	Domain                     string                             `json:"domain,omitempty"`
	EmailAddress               string                             `json:"emailAddress,omitempty"`
	ExpirationTime             string                             `json:"expirationTime,omitempty"`
	Id                         string                             `json:"id,omitempty"`
	Kind                       string                             `json:"kind,omitempty"`
	PendingOwner               bool                               `json:"pendingOwner,omitempty"`
	PermissionDetails          []*DrivePermissionDetails          `json:"permissionDetails,omitempty"`
	PhotoLink                  string                             `json:"photoLink,omitempty"`
	Role                       string                             `json:"role,omitempty"`
	TeamDrivePermissionDetails []*DriveTeamDrivePermissionDetails `json:"teamDrivePermissionDetails,omitempty"`
	Type                       string                             `json:"type,omitempty"`
	View                       string                             `json:"view,omitempty"`
}

// DrivePermissionDetails represents details for a Google Drive v3 Permission.
type DrivePermissionDetails struct {
	Inherited      bool   `json:"inherited,omitempty"`
	InheritedFrom  string `json:"inheritedFrom,omitempty"`
	PermissionType string `json:"permissionType,omitempty"`
	Role           string `json:"role,omitempty"`
}

// DriveTeamDrivePermissionDetails represents team drive details for a Google Drive v3 Permission.
type DriveTeamDrivePermissionDetails struct {
	Inherited               bool   `json:"inherited,omitempty"`
	InheritedFrom           string `json:"inheritedFrom,omitempty"`
	Role                    string `json:"role,omitempty"`
	TeamDrivePermissionType string `json:"teamDrivePermissionType,omitempty"`
}

// FileListDl represents the retrieved folder tree and file list.
type FileListDl struct {
	SearchedFolder       *DriveFile    `json:"searchedFolder,omitempty"`
	FolderTree           *FolderTree   `json:"folderTree,omitempty"`
	FileList             []FileListEle `json:"fileList,omitempty"`
	TotalNumberOfFiles   int64         `json:"totalNumberOfFiles,omitempty"`
	TotalNumberOfFolders int64         `json:"totalNumberOfFolders,omitempty"`
}

// FolderTree represents the folder hierarchy.
type FolderTree struct {
	IDs     [][]string `json:"id,omitempty"`
	Names   []string   `json:"names,omitempty"`
	Folders []string   `json:"folders,omitempty"`
}

// FileListEle represents files belonging to a single folder in the tree.
type FileListEle struct {
	FolderTree []string     `json:"folderTree"`
	Files      []*DriveFile `json:"files"`
}

type driveFileListResponse struct {
	Files         []*DriveFile `json:"files,omitempty"`
	NextPageToken string       `json:"nextPageToken,omitempty"`
}

type driveAPIErrorResponse struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type forFT struct {
	Name   string
	ID     string
	Parent string
	Tree   []string
}

type folderTr struct {
	Temp   [][]forFT
	Search string
}

func doDriveJSONGet(client *http.Client, reqURL, rkID, resourceKey string, dst any) error {
	req, err := http.NewRequest(http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	setResourceKeyHeader(req, rkID, resourceKey)
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var apiErr driveAPIErrorResponse
		if jsonErr := json.Unmarshal(body, &apiErr); jsonErr == nil && apiErr.Error.Message != "" {
			return fmt.Errorf("HTTP %d: %s", res.StatusCode, apiErr.Error.Message)
		}
		return fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}

	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("failed to decode Drive API response: %w", err)
	}
	return nil
}

// getDriveFileInf retrieves metadata for a single Google Drive file or folder via Drive v3 REST API.
func getDriveFileInf(client *http.Client, apiKey, fileID, resourceKey, fields string) (*DriveFile, error) {
	base := strings.TrimRight(driveAPIBaseURL, "/")
	u, err := url.Parse(base + "/files/" + url.PathEscape(fileID))
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("alt", "json")
	q.Set("prettyPrint", "false")
	q.Set("supportsAllDrives", "true")
	if fields != "" {
		q.Set("fields", fields)
	}
	if apiKey != "" {
		q.Set("key", apiKey)
	}
	u.RawQuery = q.Encode()

	var file DriveFile
	if err := doDriveJSONGet(client, u.String(), fileID, resourceKey, &file); err != nil {
		return nil, err
	}
	return &file, nil
}

// listDriveFiles performs a single paginated Drive v3 files.list call.
func listDriveFiles(client *http.Client, apiKey, driveID, pageToken, qStr, fields, rkID, resourceKey string) (*driveFileListResponse, error) {
	base := strings.TrimRight(driveAPIBaseURL, "/")
	u, err := url.Parse(base + "/files")
	if err != nil {
		return nil, err
	}
	q := u.Query()
	q.Set("alt", "json")
	q.Set("prettyPrint", "false")
	q.Set("pageSize", "1000")
	q.Set("orderBy", "name")
	q.Set("q", qStr)
	q.Set("supportsAllDrives", "true")
	q.Set("includeItemsFromAllDrives", "true")
	if fields != "" {
		q.Set("fields", fields)
	}
	if pageToken != "" {
		q.Set("pageToken", pageToken)
	}
	if driveID != "" {
		q.Set("corpora", "drive")
		q.Set("driveId", driveID)
	}
	if apiKey != "" {
		q.Set("key", apiKey)
	}
	u.RawQuery = q.Encode()

	var resp driveFileListResponse
	if err := doDriveJSONGet(client, u.String(), rkID, resourceKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// listDriveFilesAll retrieves all pages for a Drive v3 files.list query.
func listDriveFilesAll(client *http.Client, apiKey, driveID, qStr, fields, rkID, resourceKey string) ([]*DriveFile, error) {
	var all []*DriveFile
	nextPageToken := ""
	for {
		resp, err := listDriveFiles(client, apiKey, driveID, nextPageToken, qStr, fields, rkID, resourceKey)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Files...)
		if resp.NextPageToken == "" {
			break
		}
		nextPageToken = resp.NextPageToken
	}
	return all, nil
}

func appendTreeID(parents []string, id string) []string {
	tree := make([]string, len(parents)+1)
	copy(tree, parents)
	tree[len(parents)] = id
	return tree
}

func getAllFoldersRecursively(client *http.Client, apiKey, driveID, id string, parents []string, fls *folderTr, rkID, resourceKey string) error {
	q := "'" + id + "' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false"
	files, err := listDriveFilesAll(client, apiKey, driveID, q, driveFolderListFields, rkID, resourceKey)
	if err != nil {
		return err
	}
	var batch []forFT
	for _, e := range files {
		parent := ""
		if len(e.Parents) > 0 {
			parent = e.Parents[0]
		}
		batch = append(batch, forFT{
			ID:     e.Id,
			Name:   e.Name,
			Parent: parent,
			Tree:   appendTreeID(parents, id),
		})
	}
	if len(batch) > 0 {
		fls.Temp = append(fls.Temp, batch)
		for _, e := range batch {
			if err := getAllFoldersRecursively(client, apiKey, driveID, e.ID, e.Tree, fls, rkID, resourceKey); err != nil {
				return err
			}
		}
	}
	return nil
}

func createFolderTreeID(files []*DriveFile, id string, parents []string, fls *folderTr) {
	var batch []forFT
	for _, e := range files {
		if len(e.Parents) > 0 && e.Parents[0] == id {
			batch = append(batch, forFT{
				ID:     e.Id,
				Name:   e.Name,
				Parent: e.Parents[0],
				Tree:   appendTreeID(parents, id),
			})
		}
	}
	if len(batch) > 0 {
		fls.Temp = append(fls.Temp, batch)
		for _, e := range batch {
			createFolderTreeID(files, e.ID, e.Tree, fls)
		}
	}
}

func (fr *folderTr) toFolderTree(searchFolderName string) *FolderTree {
	ft := &FolderTree{}
	ft.Folders = append(ft.Folders, fr.Search)
	ft.Names = append(ft.Names, searchFolderName)
	ft.IDs = append(ft.IDs, []string{fr.Search})
	for _, batch := range fr.Temp {
		for _, f := range batch {
			ft.Folders = append(ft.Folders, f.ID)
			ft.IDs = append(ft.IDs, appendTreeID(f.Tree, f.ID))
			ft.Names = append(ft.Names, f.Name)
		}
	}
	return ft
}

// getDriveFileList retrieves the complete folder tree and file list under folderID via Drive v3 REST API.
func getDriveFileList(client *http.Client, apiKey, folderID, resourceKey string, mimeTypes []string) (*FileListDl, error) {
	searchFolder, err := getDriveFileInf(client, apiKey, folderID, resourceKey, driveFolderMetaFields)
	if err != nil {
		return nil, err
	}
	if resourceKey == "" && searchFolder.ResourceKey != "" {
		resourceKey = searchFolder.ResourceKey
	}

	tr := &folderTr{Search: searchFolder.Id}
	if searchFolder.Shared {
		if err := getAllFoldersRecursively(client, apiKey, searchFolder.DriveId, searchFolder.Id, nil, tr, searchFolder.Id, resourceKey); err != nil {
			return nil, err
		}
	} else {
		q := "mimeType='application/vnd.google-apps.folder' and trashed=false"
		allFolders, err := listDriveFilesAll(client, apiKey, searchFolder.DriveId, q, driveFolderListFields, searchFolder.Id, resourceKey)
		if err != nil {
			return nil, err
		}
		createFolderTreeID(allFolders, searchFolder.Id, nil, tr)
	}
	ft := tr.toFolderTree(searchFolder.Name)

	mType := buildMimeTypeQuery(mimeTypes)

	result := &FileListDl{
		SearchedFolder: searchFolder,
		FolderTree:     ft,
	}

	var totalFiles int64
	for i, id := range ft.Folders {
		q := "'" + id + "' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false" + mType
		files, err := listDriveFilesAll(client, apiKey, searchFolder.DriveId, q, driveListDefFields, searchFolder.Id, resourceKey)
		if err != nil {
			return nil, err
		}
		var fe FileListEle
		fe.FolderTree = ft.IDs[i]
		fe.Files = append(fe.Files, files...)
		result.FileList = append(result.FileList, fe)
		totalFiles += int64(len(fe.Files))
	}

	result.TotalNumberOfFolders = int64(len(result.FolderTree.Folders))
	result.TotalNumberOfFiles = totalFiles
	return result, nil
}
