package api

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/forceu/gokapi/internal/configuration"
	"github.com/forceu/gokapi/internal/configuration/database"
	"github.com/forceu/gokapi/internal/helper"
	"github.com/forceu/gokapi/internal/models"
	"github.com/forceu/gokapi/internal/storage"
	"github.com/forceu/gokapi/internal/storage/filerequest"
	"github.com/forceu/gokapi/internal/test"
	"github.com/forceu/gokapi/internal/test/testconfiguration"
	"github.com/forceu/gokapi/internal/webserver/ratelimiter"
)

func TestMain(m *testing.M) {
	testconfiguration.Create(true)
	configuration.Load()
	configuration.ConnectDatabase()
	generateTestData()
	ratelimiter.SetUnitTestMode(true)
	exitVal := m.Run()
	testconfiguration.Delete()
	os.Exit(exitVal)
}

const (
	idInvalidUser            = 99
	idSuperAdmin             = 100
	idAdmin                  = 101
	idUser                   = 102
	idApiKeyAdmin            = "ApiKeyAdmin"
	idApiKeySuperAdmin       = "ApiKeySuperAdmin"
	idPublicApiKeySuperAdmin = "OGeidahfiep1Akeevahkoh1quechieP6ael"
	idFileUser               = "newTestFile"
	idFileAdmin              = "otherTestFile"
)

func generateTestData() {
	newUser := models.User{
		Id:            idUser,
		Name:          "TestUser",
		Permissions:   models.UserPermissionNone,
		UserLevel:     models.UserLevelUser,
		ResetPassword: false,
	}
	newAdmin := models.User{
		Id:            idAdmin,
		Name:          "TestAdmin",
		Permissions:   models.UserPermissionAll,
		UserLevel:     models.UserLevelAdmin,
		ResetPassword: false,
	}
	newSuperAdmin := models.User{
		Id:            idSuperAdmin,
		Name:          "TestSuperAdmin",
		Permissions:   models.UserPermissionAll,
		UserLevel:     models.UserLevelSuperAdmin,
		ResetPassword: false,
	}
	database.SaveUser(newUser, false)
	database.SaveUser(newAdmin, false)
	database.SaveUser(newSuperAdmin, false)
	database.SaveApiKey(models.ApiKey{
		Id:           idApiKeyAdmin,
		PublicId:     idApiKeyAdmin,
		FriendlyName: "Admin",
		Permissions:  models.ApiPermNone,
		UserId:       idAdmin,
	})
	database.SaveApiKey(models.ApiKey{
		Id:           idApiKeySuperAdmin,
		PublicId:     idPublicApiKeySuperAdmin,
		FriendlyName: "SuperAdmin",
		Permissions:  models.ApiPermNone,
		UserId:       idSuperAdmin,
	})
	database.SaveMetaData(models.File{
		Id:                 idFileUser,
		Name:               idFileUser + "Name",
		SHA1:               "e017693e4a04a59d0b0f400fe98177fe7ee13cf7",
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
		UserId:             idUser,
	})
	database.SaveMetaData(models.File{
		Id:                 idFileAdmin,
		Name:               idFileAdmin + "Name",
		SHA1:               "e017693e4a04a59d0b0f400fe98177fe7ee13cf7",
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
		UserId:             idAdmin,
	})
}

func getRecorder(url, apikey string, headers []test.Header) (*httptest.ResponseRecorder, *http.Request) {
	return getRecorderWithBody(url, apikey, "GET", headers, nil)
}

func getRecorderWithBody(url, apikey, method string, headers []test.Header, body io.Reader) (*httptest.ResponseRecorder, *http.Request) {
	var passedHeaders []test.Header
	if apikey != "" {
		passedHeaders = append(passedHeaders, test.Header{
			Name:  "apikey",
			Value: apikey,
		})
	}
	for _, header := range headers {
		passedHeaders = append(passedHeaders, header)
	}
	return test.GetRecorder(method, url, nil, passedHeaders, body)
}

func testAuthorisation(t *testing.T, url string, requiredPermission models.ApiPermission) models.ApiKey {
	w, r := getRecorder(url, "", []test.Header{{}})
	Process(w, r)
	test.IsEqualBool(t, w.Code != 200, true)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Unauthorized","ErrorCode":2}`)

	w, r = getRecorder(url, "invalid", []test.Header{{}})
	Process(w, r)
	test.IsEqualBool(t, w.Code != 200, true)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Unauthorized","ErrorCode":2}`)

	newApiKeyUser := generateNewKey(false, idUser, "", "")
	w, r = getRecorder(url, newApiKeyUser.Id, []test.Header{{}})
	Process(w, r)
	test.IsEqualBool(t, w.Code != 200, true)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Unauthorized","ErrorCode":2}`)

	for _, permission := range getAvailableApiPermissions() {
		if permission == requiredPermission {
			continue
		}
		setPermissionApikey(t, newApiKeyUser.Id, permission)
		w, r = getRecorder(url, newApiKeyUser.Id, []test.Header{{}})
		Process(w, r)
		test.IsEqualBool(t, w.Code != 200, true)
		test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Unauthorized","ErrorCode":2}`)
		removePermissionApikey(t, newApiKeyUser.Id, permission)
	}
	newApiKeyUser.Permissions = getPermissionAll()
	newApiKeyUser.RemovePermission(requiredPermission)
	database.SaveApiKey(newApiKeyUser)
	w, r = getRecorder(url, newApiKeyUser.Id, []test.Header{{}})
	Process(w, r)
	test.IsEqualBool(t, w.Code != 200, true)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Unauthorized","ErrorCode":2}`)
	newApiKeyUser.Permissions = models.ApiPermNone
	newApiKeyUser.GrantPermission(requiredPermission)
	database.SaveApiKey(newApiKeyUser)
	return newApiKeyUser
}

type invalidParameterValue struct {
	Value         string
	ErrorMessage  string
	ErrorMessages []string
	StatusCode    int
}

func testInvalidParameters(t *testing.T, url, apiKey string, validHeaders []test.Header, headerName string, invalidValues []invalidParameterValue) {
	t.Helper()
	for _, invalidHeader := range invalidValues {
		headers := make([]test.Header, len(validHeaders))
		copy(headers, validHeaders)
		headers = append(headers, test.Header{
			Name:  headerName,
			Value: invalidHeader.Value,
		})
		w, r := getRecorderWithBody(url, apiKey, "GET", headers, nil)
		Process(w, r)
		test.IsEqualInt(t, w.Code, invalidHeader.StatusCode)
		if len(invalidHeader.ErrorMessages) > 0 {
			test.ResponseBodyIsWithAlternate(t, w, invalidHeader.ErrorMessages)
		} else {
			test.ResponseBodyIs(t, w, invalidHeader.ErrorMessage)
		}
		if invalidHeader.Value == "" {
			w, r = getRecorder(url, apiKey, validHeaders)
			Process(w, r)
			test.IsEqualInt(t, w.Code, invalidHeader.StatusCode)
			test.ResponseBodyIs(t, w, invalidHeader.ErrorMessage)
		}
	}
}

func testInvalidUserId(t *testing.T, url, apiKey string, validHeaders []test.Header) {
	t.Helper()
	const headerUserId = "userid"

	var invalidParameter = []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header userid is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        strconv.Itoa(idInvalidUser),
			ErrorMessage: `{"Result":"error","ErrorMessage":"Invalid user id provided.","ErrorCode":5}`,
			StatusCode:   404,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid value in header userid supplied","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value: strconv.Itoa(idUser),
			ErrorMessages: []string{`{"Result":"error","ErrorMessage":"Cannot modify yourself","ErrorCode":19}`,
				`{"Result":"error","ErrorMessage":"Cannot delete yourself","ErrorCode":19}`,
				`{"Result":"error","ErrorMessage":"Cannot reset password of yourself","ErrorCode":19}`},
			StatusCode: 400,
		},
		{
			Value: strconv.Itoa(idSuperAdmin),
			ErrorMessages: []string{`{"Result":"error","ErrorMessage":"Cannot modify super admin","ErrorCode":19}`,
				`{"Result":"error","ErrorMessage":"Cannot delete super admin","ErrorCode":19}`,
				`{"Result":"error","ErrorMessage":"Cannot reset password of super admin","ErrorCode":19}`},
			StatusCode: 400,
		},
	}
	testInvalidParameters(t, url, apiKey, validHeaders, headerUserId, invalidParameter)
}

func testInvalidApiKey(t *testing.T, url, apiKey string, validHeaders []test.Header) {
	t.Helper()
	const headerApiKey = "targetKey"

	var invalidParameter = []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header targetKey is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Invalid key ID provided.","ErrorCode":5}`,
			StatusCode:   404,
		},
		{
			Value: idApiKeySuperAdmin,
			ErrorMessages: []string{`{"Result":"error","ErrorMessage":"No permission to delete this API key","ErrorCode":6}`,
				`{"Result":"error","ErrorMessage":"No permission to edit this API key","ErrorCode":6}`},
			StatusCode: 401,
		},
		{
			Value: idPublicApiKeySuperAdmin,
			ErrorMessages: []string{`{"Result":"error","ErrorMessage":"No permission to delete this API key","ErrorCode":6}`,
				`{"Result":"error","ErrorMessage":"No permission to edit this API key","ErrorCode":6}`},
			StatusCode: 401,
		},
		{
			Value: idApiKeyAdmin,
			ErrorMessages: []string{`{"Result":"error","ErrorMessage":"No permission to delete this API key","ErrorCode":6}`,
				`{"Result":"error","ErrorMessage":"No permission to edit this API key","ErrorCode":6}`},
			StatusCode: 401,
		},
	}
	testInvalidParameters(t, url, apiKey, validHeaders, headerApiKey, invalidParameter)
}

func testInvalidFileId(t *testing.T, url, apiKey string, isReplacingCall bool) {
	t.Helper()
	const headerId = "id"
	const headerIdReplace = "idNewContent"

	header := headerId
	if isReplacingCall {
		header = headerIdReplace
	}

	var invalidParameter = []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header id is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalidFile",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Invalid id provided.","ErrorCode":5}`,
			StatusCode:   404,
		},
		{
			Value:        idFileAdmin,
			ErrorMessage: `{"Result":"error","ErrorMessage":"No permission to duplicate this file","ErrorCode":6}`,
			StatusCode:   401,
		},
	}
	testInvalidParameters(t, url, apiKey, []test.Header{{}}, header, invalidParameter)
}

func TestInvalidRouting(t *testing.T) {

	const apiUrl = "/invalid"
	w, r := getRecorder(apiUrl, "invalid", []test.Header{{}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Invalid request","ErrorCode":1}`)
}

// ## /user/##

func TestUserCreate(t *testing.T) {
	const apiUrl = "/user/create"
	const headerUsername = "username"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)

	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUsername,
		Value: "1234",
	}})
	Process(w, r)
	test.ResponseBodyIs(t, w, `{"id":103,"name":"1234","permissions":0,"userLevel":2,"lastOnline":0,"resetPassword":false}`)

	var invalidParameter = []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header username is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "1",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Invalid username provided.","ErrorCode":6}`,
			StatusCode:   400,
		},
		{
			Value:        "1234",
			ErrorMessage: `{"Result":"error","ErrorMessage":"User already exists.","ErrorCode":7}`,
			StatusCode:   409,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, []test.Header{{}}, headerUsername, invalidParameter)

	defer test.ExpectPanic(t)
	apiCreateUser(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestUserChangeRank(t *testing.T) {
	const apiUrl = "/user/changeRank"
	const headerUserId = "userid"
	const headerNewRank = "newRank"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)

	testInvalidUserId(t, apiUrl, apiKey.Id, []test.Header{{Name: headerNewRank, Value: "admin"}})
	var validHeaders = []test.Header{
		{
			Name:  headerUserId,
			Value: strconv.Itoa(idAdmin),
		},
	}
	invalidParameter := []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header newRank is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid rank","ErrorCode":4}`,
			StatusCode:   400,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, validHeaders, headerNewRank, invalidParameter)

	user, ok := database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqual(t, user.UserLevel, models.UserLevelAdmin)
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(idAdmin),
	}, {
		Name:  headerNewRank,
		Value: "USER",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqual(t, user.UserLevel, models.UserLevelUser)
	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(idAdmin),
	}, {
		Name:  headerNewRank,
		Value: "ADMIN",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqual(t, user.UserLevel, models.UserLevelUser)
	user, _ = database.GetUser(idUser)
	user.UserLevel = models.UserLevelAdmin
	database.SaveUser(user, false)

	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(idAdmin),
	}, {
		Name:  headerNewRank,
		Value: "ADMIN",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqual(t, user.UserLevel, models.UserLevelAdmin)

	user, _ = database.GetUser(idUser)
	user.UserLevel = models.UserLevelUser
	database.SaveUser(user, false)

	defer test.ExpectPanic(t)
	apiChangeUserRank(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestUserChangeRankPermissions(t *testing.T) {
	const apiUrl = "/user/changeRank"
	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)

	originalEditor, ok := database.GetUser(idUser)
	test.IsEqualBool(t, ok, true)
	defer database.SaveUser(originalEditor, false)

	// The editing user is an admin, but only has some of the permissions
	editor := originalEditor
	editor.UserLevel = models.UserLevelAdmin
	editor.Permissions = models.UserPermReplaceUploads | models.UserPermListOtherUploads | models.UserPermManageLogs
	database.SaveUser(editor, false)

	database.SaveUser(models.User{
		Name:        "ToChangeRank",
		UserLevel:   models.UserLevelUser,
		Permissions: models.UserPermEditOtherUploads,
	}, true)
	target, ok := database.GetUserByName("ToChangeRank")
	test.IsEqualBool(t, ok, true)
	defer database.DeleteUser(target.Id)

	changeRank := func(newRank string) {
		t.Helper()
		w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{
			{Name: "userid", Value: strconv.Itoa(target.Id)},
			{Name: "newRank", Value: newRank},
		})
		Process(w, r)
		test.IsEqualInt(t, w.Code, 200)
		target, ok = database.GetUser(target.Id)
		test.IsEqualBool(t, ok, true)
	}

	// Promoting only grants the editor's permissions and keeps existing ones
	changeRank("ADMIN")
	test.IsEqual(t, target.UserLevel, models.UserLevelAdmin)
	test.IsEqual(t, target.Permissions, editor.Permissions|models.UserPermEditOtherUploads)

	// Give the target permissions that the editor does not have
	target.GrantPermission(models.UserPermDeleteOtherUploads | models.UserPermGuestUploads | models.UserPermManageUsers)
	database.SaveUser(target, false)

	targetKey := generateNewKey(false, target.Id, "", "")
	defer database.DeleteApiKey(targetKey.Id)
	for _, permission := range []models.ApiPermission{models.ApiPermReplace, models.ApiPermManageLogs,
		models.ApiPermManageFileRequests, models.ApiPermManageUsers} {
		setPermissionApikey(t, targetKey.Id, permission)
	}

	// Demoting only revokes the editor's permissions, except ManageUsers, which is always revoked
	changeRank("USER")
	test.IsEqual(t, target.UserLevel, models.UserLevelUser)
	test.IsEqual(t, target.Permissions, models.UserPermEditOtherUploads|models.UserPermDeleteOtherUploads|models.UserPermGuestUploads)

	// API permissions are only removed if the target lost the related user permission
	targetKey, ok = database.GetApiKey(targetKey.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, targetKey.HasPermission(models.ApiPermReplace), false)
	test.IsEqualBool(t, targetKey.HasPermission(models.ApiPermManageLogs), false)
	test.IsEqualBool(t, targetKey.HasPermission(models.ApiPermManageUsers), false)
	test.IsEqualBool(t, targetKey.HasPermission(models.ApiPermManageFileRequests), true)
}

func TestUserDelete(t *testing.T) {
	const apiUrl = "/user/delete"
	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)
	user, ok := database.GetUser(apiKey.UserId)
	test.IsEqualBool(t, ok, true)
	user.GrantPermission(models.UserPermDeleteOtherUploads)
	database.SaveUser(user, false)
	testInvalidUserId(t, apiUrl, apiKey.Id, []test.Header{})
	testDeleteUserCall(t, apiKey.Id, deleteUserCallModeDeleteFiles)
	testDeleteUserCall(t, apiKey.Id, deleteUserCallModeKeepFiles)
	testDeleteUserCall(t, apiKey.Id, deleteUserCallModeInvalidOperator)

	user.RemovePermission(models.UserPermDeleteOtherUploads)
	database.SaveUser(user, false)
	testDeleteUserCall(t, apiKey.Id, deleteUserCallModeNoPermission)

	defer test.ExpectPanic(t)
	apiDeleteUser(nil, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

const (
	deleteUserCallModeDeleteFiles     = iota
	deleteUserCallModeKeepFiles       = iota
	deleteUserCallModeInvalidOperator = iota
	deleteUserCallModeNoPermission    = iota
)

func testDeleteUserCall(t *testing.T, apiKey string, mode int) {
	const apiUrl = "/user/delete"
	const headerUserId = "userid"
	const headerDeleteFiles = "deleteFiles"

	user := models.User{
		Name:      "ToDelete",
		UserLevel: models.UserLevelAdmin,
	}
	database.SaveUser(user, true)
	retrievedUser, ok := database.GetUserByName("ToDelete")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, retrievedUser.Id != idUser, true)
	session := models.Session{
		RenewAt:    2147483645,
		ValidUntil: 2147483645,
		UserId:     retrievedUser.Id,
	}
	database.SaveSession("sessionApiDelete", session)
	_, ok = database.GetSession("sessionApiDelete")
	test.IsEqualBool(t, ok, true)
	userApiKey := generateNewKey(false, retrievedUser.Id, "", "")
	_, ok = database.GetApiKey(userApiKey.Id)
	test.IsEqualBool(t, ok, true)
	testFile := models.File{
		Id:                 "testFileApiDelete",
		Name:               "testFileApiDelete",
		UserId:             retrievedUser.Id,
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
	}
	database.SaveMetaData(testFile)
	testFile, ok = database.GetMetaDataById("testFileApiDelete")
	test.IsEqualBool(t, ok, true)
	test.IsEqualInt(t, testFile.UserId, retrievedUser.Id)

	var deleteMetaFile string
	switch mode {
	case deleteUserCallModeDeleteFiles:
		deleteMetaFile = "true"
	case deleteUserCallModeKeepFiles:
		deleteMetaFile = "false"
	case deleteUserCallModeInvalidOperator:
		deleteMetaFile = "invalid"
	case deleteUserCallModeNoPermission:
		deleteMetaFile = "false"
	}

	w, r := getRecorder(apiUrl, apiKey, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(retrievedUser.Id),
	}, {
		Name:  headerDeleteFiles,
		Value: deleteMetaFile,
	}})
	Process(w, r)

	switch mode {
	case deleteUserCallModeDeleteFiles:
		fallthrough
	case deleteUserCallModeKeepFiles:
		test.IsEqualInt(t, w.Code, 200)
		_, ok = database.GetUser(retrievedUser.Id)
		test.IsEqualBool(t, ok, false)
		_, ok = database.GetSession("sessionApiDelete")
		test.IsEqualBool(t, ok, false)
		_, ok = database.GetApiKey(userApiKey.Id)
		test.IsEqualBool(t, ok, false)
		testFile, ok = database.GetMetaDataById("testFileApiDelete")
		test.IsEqualBool(t, ok, mode == deleteUserCallModeKeepFiles)
		if mode == deleteUserCallModeKeepFiles {
			test.IsEqualBool(t, ok, true)
			test.IsEqualInt(t, testFile.UserId, idUser)
		} else {
			test.IsEqualBool(t, ok, false)
		}
	case deleteUserCallModeInvalidOperator:
		test.IsEqualInt(t, w.Code, 400)
		_, ok = database.GetUser(retrievedUser.Id)
		test.IsEqualBool(t, ok, true)

		database.DeleteMetaData(testFile.Id)
		database.DeleteUser(retrievedUser.Id)
	case deleteUserCallModeNoPermission:
		test.IsEqualInt(t, w.Code, 401)
		_, ok = database.GetUser(retrievedUser.Id)
		test.IsEqualBool(t, ok, true)

		database.DeleteMetaData(testFile.Id)
		database.DeleteUser(retrievedUser.Id)
	}

}

func TestUserModify(t *testing.T) {
	const apiUrl = "/user/modify"
	const headerUserId = "userid"
	const headerPermission = "userpermission"
	const headerModifier = "permissionModifier"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)
	testInvalidUserId(t, apiUrl, apiKey.Id, []test.Header{{Name: headerPermission, Value: "PERM_REPLACE"}, {Name: headerModifier, Value: "GRANT"}})

	var validHeaders = []test.Header{
		{
			Name:  headerUserId,
			Value: strconv.Itoa(idAdmin),
		}, {
			Name:  headerModifier,
			Value: "GRANT",
		},
	}
	invalidParameter := []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header userpermission is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid permission","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "PERM_REPLACEE",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid permission","ErrorCode":4}`,
			StatusCode:   400,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, validHeaders, headerPermission, invalidParameter)

	user := models.User{
		Name:        "ToModify",
		UserLevel:   models.UserLevelAdmin,
		Permissions: models.UserPermissionNone,
	}
	database.SaveUser(user, true)
	retrievedUser, ok := database.GetUserByName("ToModify")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, retrievedUser.Id != idUser, true)

	editor, ok := database.GetUser(idUser)
	test.IsEqualBool(t, ok, true)
	defer database.SaveUser(editor, false)
	defer database.DeleteUser(retrievedUser.Id)

	getTarget := func() models.User {
		target, ok := database.GetUser(retrievedUser.Id)
		test.IsEqualBool(t, ok, true)
		return target
	}

	for permission, name := range getUserPermMap(t) {
		// The editing user cannot grant a permission that they do not have
		removeUserPermission(t, idUser, permission)
		w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{
			{Name: headerUserId, Value: strconv.Itoa(retrievedUser.Id)},
			{Name: headerPermission, Value: name},
			{Name: headerModifier, Value: "GRANT"},
		})
		Process(w, r)
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Cannot grant rights the user does not have","ErrorCode":6}`)
		test.IsEqual(t, getTarget().Permissions, models.UserPermissionNone)

		grantUserPermission(t, idUser, permission)
		// Granting twice must have the same result as granting once
		testUserModifyCall(t, apiKey.Id, retrievedUser.Id, name, true)
		testUserModifyCall(t, apiKey.Id, retrievedUser.Id, name, true)
		test.IsEqual(t, getTarget().Permissions, permission)

		testUserModifyCall(t, apiKey.Id, retrievedUser.Id, name, false)
		testUserModifyCall(t, apiKey.Id, retrievedUser.Id, name, false)
		test.IsEqual(t, getTarget().Permissions, models.UserPermissionNone)
	}

	// Revoking a permission also removes the related API permission from the target's keys
	targetKey := generateNewKey(false, retrievedUser.Id, "", "")
	testUserModifyCall(t, apiKey.Id, retrievedUser.Id, "PERM_REPLACE", true)
	setPermissionApikey(t, targetKey.Id, models.ApiPermReplace)
	testUserModifyCall(t, apiKey.Id, retrievedUser.Id, "PERM_REPLACE", false)
	targetKey, ok = database.GetApiKey(targetKey.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, targetKey.HasPermission(models.ApiPermReplace), false)
	database.DeleteApiKey(targetKey.Id)

	// PERM_USERS cannot be granted to a user with the rank "user"
	target := getTarget()
	target.UserLevel = models.UserLevelUser
	database.SaveUser(target, false)
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{
		{Name: headerUserId, Value: strconv.Itoa(retrievedUser.Id)},
		{Name: headerPermission, Value: "PERM_USERS"},
		{Name: headerModifier, Value: "GRANT"},
	})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Cannot grant manage user permission to non-admin user","ErrorCode":19}`)
	test.IsEqual(t, getTarget().Permissions, models.UserPermissionNone)

	defer test.ExpectPanic(t)
	apiModifyUser(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestUserPasswordReset(t *testing.T) {
	const apiUrl = "/user/resetPassword"
	const headerUserId = "userid"
	const headerSetNewPw = "generateNewPassword"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermManageUsers)
	testInvalidUserId(t, apiUrl, apiKey.Id, []test.Header{})
	originalEditor, ok := database.GetUser(idUser)
	test.IsEqualBool(t, ok, true)
	defer database.SaveUser(originalEditor, false)

	user, ok := database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, user.ResetPassword, false)
	user.Password = "1234"
	user.Permissions = models.UserPermissionAll
	database.SaveUser(user, false)

	// Resetting is rejected if the target has any permission that the editor does not have
	editor := originalEditor
	for _, permissions := range []models.UserPermission{models.UserPermissionNone,
		models.UserPermissionAll &^ models.UserPermGuestUploads} {
		editor.Permissions = permissions
		database.SaveUser(editor, false)
		for _, newPassword := range []string{"false", "true"} {
			w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{
				{Name: headerUserId, Value: strconv.Itoa(idAdmin)},
				{Name: headerSetNewPw, Value: newPassword},
			})
			Process(w, r)
			test.IsEqualInt(t, w.Code, 400)
			test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"Cannot reset password of user with more permissions","ErrorCode":19}`)
			user, ok = database.GetUser(idAdmin)
			test.IsEqualBool(t, ok, true)
			test.IsEqualBool(t, user.ResetPassword, false)
			test.IsEqualString(t, user.Password, "1234")
		}
	}

	// With equal permissions the password can be reset
	editor.Permissions = models.UserPermissionAll
	database.SaveUser(editor, false)

	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(idAdmin),
	}, {
		Name:  headerSetNewPw,
		Value: "false",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, user.ResetPassword, true)
	test.IsEqualString(t, user.Password, "1234")
	test.ResponseBodyIs(t, w, `{"Result":"OK","password":""}`)

	user.ResetPassword = false
	database.SaveUser(user, false)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, user.ResetPassword, false)

	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(idAdmin),
	}, {
		Name:  headerSetNewPw,
		Value: "true",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	user, ok = database.GetUser(idAdmin)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, user.ResetPassword, true)
	test.IsEqualBool(t, user.Password != "1234", true)
	type response struct {
		Result   string `json:"Result"`
		Password string `json:"password"`
	}
	var resp response
	err := json.Unmarshal(w.Body.Bytes(), &resp)
	test.IsNil(t, err)
	test.IsEqualString(t, resp.Result, "OK")
	test.IsNotEmpty(t, resp.Password)

	defer test.ExpectPanic(t)
	apiResetPassword(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func testUserModifyCall(t *testing.T, apiKey string, userId int, permission string, grant bool) {
	const apiUrl = "/user/modify"
	const headerUserId = "userid"
	const headerPermission = "userpermission"
	const headerPermModifier = "permissionModifier"

	modifier := "REVOKE"
	if grant {
		modifier = "GRANT"
	}
	w, r := getRecorder(apiUrl, apiKey, []test.Header{{
		Name:  headerUserId,
		Value: strconv.Itoa(userId),
	}, {
		Name:  headerPermission,
		Value: permission,
	}, {
		Name:  headerPermModifier,
		Value: modifier,
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
}

// ## /auth ##

func TestNewApiKey(t *testing.T) {
	const apiUrl = "/auth/create"
	const headerFriendlyName = "friendlyName"
	const headerDefaultPerm = "basicPermissions"

	const (
		testNoParam = iota
		testFriendlyName
		testBasicPermission
		testBoth
	)

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermApiMod)
	keysBefore := countApiKeys()

	for i := testNoParam; i <= testBoth; i++ {
		friendlyName := "Unnamed key"
		expectedPermissions := models.ApiPermNone
		var headers []test.Header
		if i == testFriendlyName || i == testBoth {
			friendlyName = helper.GenerateRandomString(40)
			headers = append(headers, test.Header{
				Name:  headerFriendlyName,
				Value: friendlyName,
			})
		}
		if i == testBasicPermission || i == testBoth {
			headers = append(headers, test.Header{
				Name:  headerDefaultPerm,
				Value: "true",
			})
			expectedPermissions = models.ApiPermDefault
		}
		w, r := getRecorder(apiUrl, apiKey.Id, headers)
		Process(w, r)
		test.IsEqualInt(t, w.Code, 200)
		var response models.ApiKeyOutput
		err := json.Unmarshal(w.Body.Bytes(), &response)
		test.IsNil(t, err)
		test.IsEqualString(t, response.Result, "OK")
		test.IsNotEmpty(t, response.Id)
		test.IsNotEmpty(t, response.PublicId)
		test.IsEqualBool(t, response.PublicId != response.Id, true)
		retrievedKey, ok := database.GetApiKey(response.Id)
		test.IsEqualBool(t, ok, true)
		test.IsEqualString(t, response.PublicId, retrievedKey.PublicId)
		test.IsEqualString(t, retrievedKey.FriendlyName, friendlyName)
		test.IsEqualInt(t, countApiKeys(), keysBefore+i+1)
		test.IsEqual(t, retrievedKey.Permissions, expectedPermissions)
	}

	defer test.ExpectPanic(t)
	apiCreateApiKey(nil, &paramUserCreate{}, models.User{Id: 7}, apiKey)
}

func TestIsValidApiKey(t *testing.T) {
	user, apiKey, isValid := isValidApiKey("", false, models.ApiPermNone)
	test.IsEqualBool(t, isValid, false)
	_, _, isValid = isValidApiKey("invalid", false, models.ApiPermNone)
	test.IsEqualBool(t, isValid, false)
	user, apiKey, isValid = isValidApiKey("validkey", false, models.ApiPermNone)
	test.IsEqualBool(t, isValid, true)
	test.IsEqualString(t, apiKey.Id, "validkey")
	test.IsEqualInt(t, user.Id, 5)
	key, ok := database.GetApiKey("validkey")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, key.LastUsed == 0, true)
	user, apiKey, isValid = isValidApiKey("validkey", true, models.ApiPermNone)
	test.IsEqualBool(t, isValid, true)
	test.IsEqualInt(t, user.Id, 5)
	test.IsEqualString(t, apiKey.Id, "validkey")
	key, ok = database.GetApiKey("validkey")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, key.LastUsed == 0, false)

	newApiKey := generateNewKey(false, 5, "", "")
	user, _, isValid = isValidApiKey(newApiKey.Id, true, models.ApiPermNone)
	test.IsEqualBool(t, isValid, true)
	for _, permission := range getAvailableApiPermissions() {
		_, _, isValid = isValidApiKey(newApiKey.Id, true, permission)
		test.IsEqualBool(t, isValid, false)
	}
	for _, newPermission := range getAvailableApiPermissions() {
		setPermissionApikey(t, newApiKey.Id, newPermission)
		for _, permission := range getAvailableApiPermissions() {
			_, _, isValid = isValidApiKey(newApiKey.Id, true, permission)
			test.IsEqualBool(t, isValid, permission == newPermission)
		}
		removePermissionApikey(t, newApiKey.Id, newPermission)
	}
	setPermissionApikey(t, newApiKey.Id, models.ApiPermEdit|models.ApiPermDelete)
	_, _, isValid = isValidApiKey(newApiKey.Id, true, models.ApiPermEdit)
	test.IsEqualBool(t, isValid, true)
	_, _, isValid = isValidApiKey(newApiKey.Id, true, getPermissionAll())
	test.IsEqualBool(t, isValid, false)
	_, _, isValid = isValidApiKey(newApiKey.Id, true, models.ApiPermView)
	test.IsEqualBool(t, isValid, false)
}

func setPermissionApikey(t *testing.T, key string, newPermission models.ApiPermission) {
	apiKey, ok := database.GetApiKey(key)
	test.IsEqualBool(t, ok, true)
	apiKey.GrantPermission(newPermission)
	database.SaveApiKey(apiKey)
}
func removePermissionApikey(t *testing.T, key string, newPermission models.ApiPermission) {
	apiKey, ok := database.GetApiKey(key)
	test.IsEqualBool(t, ok, true)
	apiKey.RemovePermission(newPermission)
	database.SaveApiKey(apiKey)
}

func getAvailableApiPermissions() []models.ApiPermission {
	result := []models.ApiPermission{
		models.ApiPermView,
		models.ApiPermUpload,
		models.ApiPermDelete,
		models.ApiPermApiMod,
		models.ApiPermEdit,
		models.ApiPermReplace,
		models.ApiPermManageUsers,
		models.ApiPermManageLogs,
		models.ApiPermManageFileRequests,
		models.ApiPermDownload,
	}
	return result
}

func getPermissionAll() models.ApiPermission {
	allPermissions := models.ApiPermNone
	for _, permission := range getAvailableApiPermissions() {
		allPermissions += permission
	}
	return allPermissions
}

func getApiPermMap(t *testing.T) map[models.ApiPermission]string {
	result := make(map[models.ApiPermission]string)
	result[models.ApiPermView] = "PERM_VIEW"
	result[models.ApiPermUpload] = "PERM_UPLOAD"
	result[models.ApiPermDelete] = "PERM_DELETE"
	result[models.ApiPermApiMod] = "PERM_API_MOD"
	result[models.ApiPermEdit] = "PERM_EDIT"
	result[models.ApiPermReplace] = "PERM_REPLACE"
	result[models.ApiPermManageUsers] = "PERM_MANAGE_USERS"
	result[models.ApiPermManageLogs] = "PERM_MANAGE_LOGS"
	result[models.ApiPermManageFileRequests] = "PERM_MANAGE_FILE_REQUESTS"
	result[models.ApiPermDownload] = "PERM_DOWNLOAD"

	sum := 0
	for perm := range result {
		sum = sum + int(perm)
	}
	if sum != int(getPermissionAll()) {
		t.Fatal("List of permissions are incorrect")
	}

	return result
}

func getUserPermMap(t *testing.T) map[models.UserPermission]string {
	result := make(map[models.UserPermission]string)
	result[models.UserPermReplaceUploads] = "PERM_REPLACE"
	result[models.UserPermListOtherUploads] = "PERM_LIST"
	result[models.UserPermEditOtherUploads] = "PERM_EDIT"
	result[models.UserPermReplaceOtherUploads] = "PERM_REPLACE_OTHER"
	result[models.UserPermDeleteOtherUploads] = "PERM_DELETE"
	result[models.UserPermManageLogs] = "PERM_LOGS"
	result[models.UserPermManageApiKeys] = "PERM_API"
	result[models.UserPermManageUsers] = "PERM_USERS"
	result[models.UserPermGuestUploads] = "PERM_GUEST_UPLOAD"

	sum := 0
	for perm := range result {
		sum = sum + int(perm)
	}
	if sum != int(models.UserPermissionAll) {
		t.Fatal("List of permissions are incorrect")
	}
	return result
}

func grantUserPermission(t *testing.T, userId int, permission models.UserPermission) {
	user, ok := database.GetUser(userId)
	test.IsEqualBool(t, ok, true)
	user.GrantPermission(permission)
	database.SaveUser(user, false)
}
func removeUserPermission(t *testing.T, userId int, permission models.UserPermission) {
	user, ok := database.GetUser(userId)
	test.IsEqualBool(t, ok, true)
	user.RemovePermission(permission)
	database.SaveUser(user, false)
}

func TestDeleteApiKey(t *testing.T) {
	const apiUrl = "/auth/delete"
	const headerApiDelete = "targetKey"
	apiKey := testAuthorisation(t, apiUrl, models.ApiPermApiMod)
	testInvalidApiKey(t, apiUrl, apiKey.Id, []test.Header{})

	database.SaveApiKey(models.ApiKey{
		Id:       "toDelete",
		PublicId: "toDelete",
		UserId:   idUser,
	})
	_, ok := database.GetApiKey("toDelete")
	test.IsEqualBool(t, ok, true)

	invalidParameter := []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header targetKey is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Invalid key ID provided.","ErrorCode":5}`,
			StatusCode:   404,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, []test.Header{}, headerApiDelete, invalidParameter)
	_, ok = database.GetApiKey(apiKey.Id)
	test.IsEqualBool(t, ok, true)

	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerApiDelete,
		Value: apiKey.Id,
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	_, ok = database.GetApiKey(apiKey.Id)
	test.IsEqualBool(t, ok, false)

	defer test.ExpectPanic(t)
	apiDeleteKey(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func countApiKeys() int {
	return len(database.GetAllApiKeys())
}

func TestChangeFriendlyName(t *testing.T) {
	const apiUrl = "/auth/friendlyname"
	const headerApiKeyModify = "targetKey"
	const headerNewName = "friendlyName"
	apiKey := testAuthorisation(t, apiUrl, models.ApiPermApiMod)
	testInvalidApiKey(t, apiUrl, apiKey.Id, []test.Header{{Name: headerNewName, Value: "new name"}})
	test.IsEqualString(t, apiKey.FriendlyName, "Unnamed key")
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerApiKeyModify,
		Value: apiKey.Id,
	}, {
		Name:  headerNewName,
		Value: "New name for the key",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	key, ok := database.GetApiKey(apiKey.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualString(t, key.FriendlyName, "New name for the key")

	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerApiKeyModify,
		Value: apiKey.Id,
	}, {
		Name:  headerNewName,
		Value: "",
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)

	defer test.ExpectPanic(t)
	apiChangeFriendlyName(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestApikeyModify(t *testing.T) {
	const apiUrl = "/auth/modify"
	const headerApiKeyModify = "targetKey"
	const headerPermission = "permission"
	const headerModifier = "permissionModifier"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermApiMod)
	testInvalidApiKey(t, apiUrl, apiKey.Id, []test.Header{{Name: headerPermission, Value: "PERM_VIEW"}, {Name: headerModifier, Value: "GRANT"}})

	newApiKey := models.ApiKey{
		Id:           "modifyTest",
		PublicId:     "modifyTest",
		FriendlyName: "modifyTest",
		UserId:       idUser,
	}
	database.SaveApiKey(newApiKey)
	retrievedApiKey, ok := database.GetApiKey("modifyTest")
	test.IsEqualBool(t, ok, true)
	test.IsEqual(t, retrievedApiKey.Permissions, models.ApiPermNone)

	var validHeaders = []test.Header{
		{
			Name:  headerApiKeyModify,
			Value: retrievedApiKey.Id,
		},
		{
			Name:  headerModifier,
			Value: "GRANT",
		},
	}
	invalidParameter := []invalidParameterValue{
		{
			Value:        "",
			ErrorMessage: `{"Result":"error","ErrorMessage":"header permission is required","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid permission","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "PERM_VIEWW",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid permission","ErrorCode":4}`,
			StatusCode:   400,
		},
		{
			Value:        "PERM_REPLACE",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Insufficient user permission for owner to set this API permission","ErrorCode":6}`,
			StatusCode:   401,
		},
		{
			Value:        "PERM_MANAGE_USERS",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Insufficient user permission for owner to set this API permission","ErrorCode":6}`,
			StatusCode:   401,
		},
		{
			Value:        "PERM_MANAGE_FILE_REQUESTS",
			ErrorMessage: `{"Result":"error","ErrorMessage":"Insufficient user permission for owner to set this API permission","ErrorCode":6}`,
			StatusCode:   401,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, validHeaders, headerPermission, invalidParameter)

	grantUserPermission(t, idUser, models.UserPermReplaceUploads)
	grantUserPermission(t, idUser, models.UserPermManageUsers)
	grantUserPermission(t, idUser, models.UserPermManageLogs)
	grantUserPermission(t, idUser, models.UserPermGuestUploads)

	for permissionUint, permissionString := range getApiPermMap(t) {
		test.IsEqualBool(t, retrievedApiKey.HasPermission(permissionUint), false)
		testApiModifyCall(t, apiKey, retrievedApiKey.Id, permissionString, true)
		retrievedApiKey, ok = database.GetApiKey("modifyTest")
		test.IsEqualBool(t, ok, true)
		test.IsEqualBool(t, retrievedApiKey.HasPermission(permissionUint), true)
		testApiModifyCall(t, apiKey, retrievedApiKey.Id, permissionString, false)
		retrievedApiKey, ok = database.GetApiKey("modifyTest")
		test.IsEqualBool(t, ok, true)
		test.IsEqualBool(t, retrievedApiKey.HasPermission(permissionUint), false)
	}
	removeUserPermission(t, idUser, models.UserPermReplaceUploads)
	removeUserPermission(t, idUser, models.UserPermManageUsers)
	removeUserPermission(t, idUser, models.UserPermManageLogs)
	removeUserPermission(t, idUser, models.UserPermGuestUploads)
}

func testApiModifyCall(t *testing.T, apiKey models.ApiKey, targetKey string, permission string, grant bool) {
	const apiUrl = "/auth/modify"
	const headerApiKeyModify = "targetKey"
	const headerPermission = "permission"
	const headerModifier = "permissionModifier"

	modifier := "REVOKE"
	if grant {
		modifier = "GRANT"
	}
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{{
		Name:  headerApiKeyModify,
		Value: targetKey,
	}, {
		Name:  headerPermission,
		Value: permission,
	}, {
		Name:  headerModifier,
		Value: modifier,
	}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)

	defer test.ExpectPanic(t)
	apiModifyApiKey(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

// ## /files ##

func TestDeleteFile(t *testing.T) {
	database.SaveMetaData(models.File{
		Id:                 "smalltestfile1",
		Name:               "smalltestfile1",
		SHA1:               "03cfd743661f07975fa2f1220c5194cbaff48451",
		ExpireAt:           2147483646,
		DownloadsRemaining: 1,
		UserId:             idUser,
	})
	database.SaveMetaData(models.File{
		Id:                 "smalltestfile2",
		Name:               "smalltestfile2",
		SHA1:               "03cfd743661f07975fa2f1220c5194cbaff48451",
		ExpireAt:           2147483646,
		DownloadsRemaining: 1,
		UserId:             idSuperAdmin,
	})
	database.SaveMetaData(models.File{
		Id:                 "smalltestfileDelay",
		Name:               "smalltestfileDelay",
		SHA1:               "03cfd743661f07975fa2f1220c5194cbaff48451",
		ExpireAt:           2147483646,
		DownloadsRemaining: 1,
		UserId:             idUser,
	})
	_, ok := database.GetMetaDataById("smalltestfile1")
	test.IsEqualBool(t, ok, true)
	_, ok = database.GetMetaDataById("smalltestfile2")
	test.IsEqualBool(t, ok, true)
	_, ok = database.GetMetaDataById("smalltestfileDelay")
	test.IsEqualBool(t, ok, true)

	apiKey := testAuthorisation(t, "/files/delete", models.ApiPermDelete)
	testDeleteFileCall(t, apiKey, "", "", 400, `{"Result":"error","ErrorMessage":"header id is required","ErrorCode":4}`)
	testDeleteFileCall(t, apiKey, "invalid", "", 404, `{"Result":"error","ErrorMessage":"Invalid file ID provided.","ErrorCode":5}`)
	testDeleteFileCall(t, apiKey, "smalltestfile1", "invalid", 400, `{"Result":"error","ErrorMessage":"invalid value in header delay supplied","ErrorCode":4}`)
	testDeleteFileCall(t, apiKey, "smalltestfile1", "", 200, "")
	testDeleteFileCall(t, apiKey, "smalltestfileDelay", "1", 200, "")
	testDeleteFileCall(t, apiKey, "smalltestfile2", "", 401, `{"Result":"error","ErrorMessage":"No permission to delete this file","ErrorCode":6}`)
	_, ok = database.GetMetaDataById("smalltestfile2")
	test.IsEqualBool(t, ok, true)
	grantUserPermission(t, idUser, models.UserPermDeleteOtherUploads)
	testDeleteFileCall(t, apiKey, "smalltestfile2", "", 200, "")
	removeUserPermission(t, idUser, models.UserPermDeleteOtherUploads)

	time.Sleep(200 * time.Millisecond)
	_, ok = database.GetMetaDataById("smalltestfile1")
	test.IsEqualBool(t, ok, false)
	_, ok = database.GetMetaDataById("smalltestfile2")
	test.IsEqualBool(t, ok, false)
	file, ok := database.GetMetaDataById("smalltestfileDelay")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.PendingDeletion != 0, true)

	time.Sleep(900 * time.Millisecond)
	_, ok = database.GetMetaDataById("smalltestfileDelay")
	test.IsEqualBool(t, ok, false)
}

func testDeleteFileCall(t *testing.T, apiKey models.ApiKey, fileId, delay string, resultCode int, expectedResponse string) {
	t.Helper()
	const apiUrl = "/files/delete"
	const headerFileId = "id"
	const headerDelay = "delay"
	headers := []test.Header{{}}
	if fileId != "" {
		headers = append(headers, test.Header{Name: headerFileId, Value: fileId})
	}
	if delay != "" {
		headers = append(headers, test.Header{Name: headerDelay, Value: delay})
	}
	w, r := getRecorder(apiUrl, apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, resultCode)
	if expectedResponse != "" {
		test.ResponseBodyIs(t, w, expectedResponse)
	}

	defer test.ExpectPanic(t)
	apiDeleteFile(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestRestoreFile(t *testing.T) {
	config := configuration.Get()
	fileUser := models.File{
		Id:                 "pendingdeletion1",
		Name:               "pendingdeletion1",
		SHA1:               "pendingdeletion",
		ExpireAt:           2147483646,
		DownloadsRemaining: 1,
		UserId:             idUser,
	}
	fileAdmin := models.File{
		Id:                 "pendingdeletion2",
		Name:               "pendingdeletion2",
		SHA1:               "pendingdeletion",
		ExpireAt:           2147483646,
		DownloadsRemaining: 1,
		UserId:             idSuperAdmin,
	}
	database.SaveMetaData(fileUser)
	database.SaveMetaData(fileAdmin)
	_, ok := database.GetMetaDataById(fileUser.Id)
	test.IsEqualBool(t, ok, true)
	_, ok = database.GetMetaDataById(fileAdmin.Id)
	test.IsEqualBool(t, ok, true)

	apiKey := testAuthorisation(t, "/files/restore", models.ApiPermDelete)
	testRestoreFileCall(t, apiKey, "", 400, `{"Result":"error","ErrorMessage":"header id is required","ErrorCode":4}`)
	testRestoreFileCall(t, apiKey, "invalid", 404, `{"Result":"error","ErrorMessage":"Invalid file ID provided or file has already been deleted.","ErrorCode":5}`)
	testRestoreFileCall(t, apiKey, fileUser.Id, 200, fileUser.ToJsonResult(config.ServerUrl, config.IncludeFilename))
	testRestoreFileCall(t, apiKey, fileAdmin.Id, 401, `{"Result":"error","ErrorMessage":"No permission to restore this file","ErrorCode":6}`)

	storage.DeleteFileSchedule(fileUser.Id, 500, true)
	storage.DeleteFileSchedule(fileAdmin.Id, 500, true)

	file, ok := database.GetMetaDataById(fileUser.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.PendingDeletion != 0, true)
	file, ok = database.GetMetaDataById(fileAdmin.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.PendingDeletion != 0, true)

	testRestoreFileCall(t, apiKey, fileUser.Id, 200, fileUser.ToJsonResult(config.ServerUrl, config.IncludeFilename))
	testRestoreFileCall(t, apiKey, fileAdmin.Id, 401, `{"Result":"error","ErrorMessage":"No permission to restore this file","ErrorCode":6}`)

	file, ok = database.GetMetaDataById(fileUser.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualInt64(t, file.PendingDeletion, 0)
	file, ok = database.GetMetaDataById(fileAdmin.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.PendingDeletion != 0, true)

	startTime := time.Now()
	for {
		if time.Since(startTime) > 10*time.Second {
			t.Errorf("Timeout waiting for file to be deleted")
			break
		}
		_, ok = database.GetMetaDataById(fileAdmin.Id)
		if !ok {
			break
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}

	startTime = time.Now()
	for {
		if time.Since(startTime) > 10*time.Second {
			t.Errorf("Timeout waiting for file to be restored")
			break
		}
		file, ok = database.GetMetaDataById(fileUser.Id)
		if !ok {
			t.Errorf("File was deleted")
			break
		}
		if file.PendingDeletion == 0 {
			break
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}
	test.IsEqualInt64(t, file.PendingDeletion, 0)
	storage.DeleteFile(fileUser.Id, true)
}

func testRestoreFileCall(t *testing.T, apiKey models.ApiKey, fileId string, resultCode int, expectedResponse string) {
	t.Helper()
	const apiUrl = "/files/restore"
	const headerFileId = "id"
	headers := []test.Header{{}}
	if fileId != "" {
		headers = append(headers, test.Header{Name: headerFileId, Value: fileId})
	}
	w, r := getRecorder(apiUrl, apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, resultCode)
	if expectedResponse != "" {
		test.ResponseBodyIs(t, w, expectedResponse)
	}

	defer test.ExpectPanic(t)
	apiRestoreFile(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestList(t *testing.T) {
	const apiUrl = "/files/list"
	apiKey := testAuthorisation(t, apiUrl, models.ApiPermView)

	database.DeleteMetaData(idFileUser)
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.ResponseBodyIs(t, w, "null")
	generateTestData()

	var result []models.FileApiOutput
	grantUserPermission(t, idUser, models.UserPermListOtherUploads)
	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	err := json.Unmarshal(w.Body.Bytes(), &result)
	test.IsNil(t, err)
	test.IsEqualInt(t, len(result), 12)

	removeUserPermission(t, idUser, models.UserPermListOtherUploads)
	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	err = json.Unmarshal(w.Body.Bytes(), &result)
	test.IsNil(t, err)
	test.IsEqualInt(t, len(result), 1)
	test.IsEqualString(t, result[0].Name, "newTestFileName")
}

func TestListSingle(t *testing.T) {
	const apiUrl = "/files/list/"
	_ = testAuthorisation(t, apiUrl, models.ApiPermView)
	apiKey := testAuthorisation(t, apiUrl+"newTestFile", models.ApiPermView)
	var result models.FileApiOutput

	w, r := getRecorder(apiUrl+"newTestFile", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	err := json.Unmarshal(w.Body.Bytes(), &result)
	test.IsNil(t, err)
	test.IsEqualString(t, result.Name, "newTestFileName")

	w, r = getRecorder(apiUrl+"e4TjE7CokWK0giiLNxDL", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 401)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"No permission to view file","ErrorCode":6}`)
	w, r = getRecorder(apiUrl+"invalid", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 404)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"File not found","ErrorCode":5}`)

	grantUserPermission(t, idUser, models.UserPermListOtherUploads)
	w, r = getRecorder(apiUrl+"e4TjE7CokWK0giiLNxDL", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	err = json.Unmarshal(w.Body.Bytes(), &result)
	test.IsNil(t, err)
	test.IsEqualString(t, result.Id, "e4TjE7CokWK0giiLNxDL")
	removeUserPermission(t, idUser, models.UserPermListOtherUploads)

	defer test.ExpectPanic(t)
	apiListSingle(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestUpload(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)
	result, body := uploadNewFile(t)
	test.IsEqualString(t, result.Result, "OK")
	test.IsEqualString(t, result.FileInfo.Size, "3 B")
	test.IsEqualInt(t, result.FileInfo.DownloadsRemaining, 200)
	test.IsEqualBool(t, result.FileInfo.IsPasswordProtected, true)
	test.IsEqualString(t, result.FileInfo.UrlDownload, "http://127.0.0.1:53843/d?id="+result.FileInfo.Id)
	// newFileId := result.FileInfo.Id
	w, r := test.GetRecorder("POST", "/api/files/add", nil, []test.Header{{
		Name:  "apikey",
		Value: apiKey.Id,
	}}, body)
	Process(w, r)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"request Content-Type isn't multipart/form-data","ErrorCode":0}`)
	test.IsEqualInt(t, w.Code, 400)

	defer test.ExpectPanic(t)
	apiUploadFile(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func uploadNewFile(t *testing.T) (models.Result, *bytes.Buffer) {
	file, err := os.Open("test/fileupload.jpg")
	test.IsNil(t, err)
	defer file.Close()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", filepath.Base(file.Name()))
	test.IsNil(t, err)
	_, err = io.Copy(part, file)
	test.IsNil(t, err)
	err = writer.WriteField("allowedDownloads", "200")
	test.IsNil(t, err)
	err = writer.WriteField("expiryDays", "10")
	test.IsNil(t, err)
	err = writer.WriteField("password", "12345")
	test.IsNil(t, err)
	err = writer.Close()
	test.IsNil(t, err)
	newApiKeyUser := generateNewKey(true, idUser, "", "")
	w, r := test.GetRecorder("POST", "/api/files/add", nil, []test.Header{{
		Name:  "apikey",
		Value: newApiKeyUser.Id,
	}}, body)
	r.Header.Add("Content-Type", writer.FormDataContentType())

	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	response, err := io.ReadAll(w.Result().Body)
	test.IsNil(t, err)
	result := models.Result{}
	err = json.Unmarshal(response, &result)
	test.IsNil(t, err)
	return result, body
}

func TestDuplicate(t *testing.T) {
	const apiUrl = "/files/duplicate"
	const headerId = "id"
	const headerAllowedDownloads = "allowedDownloads"

	apiKey := testAuthorisation(t, apiUrl, models.ApiPermUpload)
	testInvalidFileId(t, apiUrl, apiKey.Id, false)

	validHeader := []test.Header{{Name: headerId, Value: idFileUser}}
	invalidParameter := []invalidParameterValue{
		{
			Value:        "invalid",
			ErrorMessage: `{"Result":"error","ErrorMessage":"invalid value in header allowedDownloads supplied","ErrorCode":4}`,
			StatusCode:   400,
		},
	}
	testInvalidParameters(t, apiUrl, apiKey.Id, validHeader, headerAllowedDownloads, invalidParameter)

	uploadedFile, _ := uploadNewFile(t)
	originalFile, ok := database.GetMetaDataById(uploadedFile.FileInfo.Id)
	test.IsEqualBool(t, ok, true)
	originalFile.DownloadCount = 20
	originalFile.PasswordHash = "abcde"
	database.SaveMetaData(originalFile)
	originalFile, ok = database.GetMetaDataById(originalFile.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualString(t, originalFile.Id, originalFile.Id)
	test.IsEqualInt(t, originalFile.DownloadCount, 20)

	for i := 0; i < 8; i++ {
		headers := []test.Header{{Name: "id", Value: originalFile.Id}}
		if i > 0 {
			if i == 1 {
				headers = append(headers, test.Header{Name: "allowedDownloads", Value: "0"})
			} else {
				headers = append(headers, test.Header{Name: "allowedDownloads", Value: "5"})
			}
		}
		if i > 2 {
			if i == 3 {
				headers = append(headers, test.Header{Name: "expiryDays", Value: "0"})
			} else {
				headers = append(headers, test.Header{Name: "expiryDays", Value: "7"})
			}
		}
		if i > 4 {
			headers = append(headers, test.Header{Name: "password", Value: "secret"})
		}
		if i > 5 {
			headers = append(headers, test.Header{Name: "originalPassword", Value: "true"})
		}
		if i > 6 {
			headers = append(headers, test.Header{Name: "filename", Value: "a_new_filename"})
		}

		w, r := getRecorder(apiUrl, apiKey.Id, headers)
		Process(w, r)
		test.IsEqualInt(t, w.Code, 200)
		output, err := io.ReadAll(w.Body)
		test.IsNil(t, err)

		var outputFile models.FileApiOutput
		err = json.Unmarshal(output, &outputFile)
		test.IsNil(t, err)

		newFile, ok := database.GetMetaDataById(outputFile.Id)
		test.IsEqualBool(t, ok, true)

		test.IsEqualString(t, newFile.Id, outputFile.Id)
		test.IsEqualBool(t, newFile.Id != originalFile.Id, true)
		if i > 6 {
			test.IsEqualString(t, newFile.Name, "a_new_filename")
		} else {
			test.IsEqualString(t, newFile.Name, originalFile.Name)
		}
		test.IsEqualString(t, newFile.Size, originalFile.Size)
		test.IsEqualString(t, newFile.SHA1, originalFile.SHA1)
		test.IsEqualBool(t, originalFile.PasswordHash == newFile.PasswordHash, i != 5)
		test.IsEqualBool(t, originalFile.ExpireAt == newFile.ExpireAt, i < 3)
		test.IsEqualBool(t, newFile.UnlimitedTime, i == 3)
		test.IsEqualInt64(t, originalFile.SizeBytes, newFile.SizeBytes)
		if i > 2 {
			test.IsEqualInt(t, newFile.DownloadsRemaining, 5)
		}
		if i == 0 {
			test.IsEqualInt(t, newFile.DownloadsRemaining, 200)
		}
		if i == 1 {
			test.IsEqualInt(t, newFile.DownloadsRemaining, 0)
		}
		test.IsEqualBool(t, newFile.UnlimitedDownloads, i == 1)
		test.IsEqualInt(t, newFile.DownloadCount, 0)
	}

	defer test.ExpectPanic(t)
	apiDuplicateFile(nil, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestChunkUpload(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)
	err := os.WriteFile("test/tmpupload", []byte("chunktestfile"), 0600)
	test.IsNil(t, err)
	body, formcontent := test.FileToMultipartFormBody(t, test.HttpTestConfig{
		UploadFileName:  "test/tmpupload",
		UploadFieldName: "file",
		PostValues: []test.PostBody{{
			Key:   "filesize",
			Value: "13",
		}, {
			Key:   "offset",
			Value: "0",
		}, {
			Key:   "uuid",
			Value: "tmpupload123",
		}},
	})
	w, r := test.GetRecorder("POST", "/api/chunk/add", nil, []test.Header{{
		Name:  "apikey",
		Value: apiKey.Id,
	}}, body)
	r.Header.Add("Content-Type", formcontent)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.ResponseBodyIs(t, w, `{"result":"OK"}`)

	body, formcontent = test.FileToMultipartFormBody(t, test.HttpTestConfig{
		UploadFileName:  "test/tmpupload",
		UploadFieldName: "file",
		PostValues: []test.PostBody{{
			Key:   "dztotalfilesize",
			Value: "13",
		}, {
			Key:   "dzchunkbyteoffset",
			Value: "0",
		}, {
			Key:   "dzuuid",
			Value: "tmpupload123",
		}},
	})
	w, r = test.GetRecorder("POST", "/api/chunk/add", nil, []test.Header{{
		Name:  "apikey",
		Value: apiKey.Id,
	}}, body)
	r.Header.Add("Content-Type", formcontent)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"strconv.ParseInt: parsing \"\": invalid syntax","ErrorCode":10}`)

	defer test.ExpectPanic(t)
	apiChunkAdd(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestChunkComplete(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)

	w, r := test.GetRecorder("POST", "/api/chunk/complete", nil, []test.Header{
		{Name: "apikey", Value: apiKey.Id},
		{Name: "uuid", Value: "tmpupload123"},
		{Name: "filename", Value: "test.upload"},
		{Name: "filesize", Value: "13"}},
		nil)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	result := struct {
		FileInfo models.FileApiOutput `json:"FileInfo"`
	}{}
	response, err := io.ReadAll(w.Result().Body)
	test.IsNil(t, err)
	err = json.Unmarshal(response, &result)
	test.IsNil(t, err)
	test.IsEqualString(t, result.FileInfo.Name, "test.upload")
	withinLastTwoSeconds := result.FileInfo.UploadDate >= time.Now().Add(-2*time.Second).Unix() &&
		result.FileInfo.UploadDate <= time.Now().Unix()
	test.IsEqualBool(t, withinLastTwoSeconds, true)

	// data.Set("filesize", "15")

	w, r = test.GetRecorder("POST", "/api/chunk/complete", nil, []test.Header{
		{Name: "apikey", Value: apiKey.Id},
		{Name: "uuid", Value: "tmpupload123"},
		{Name: "filename", Value: "test.upload"},
		{Name: "filesize", Value: "15"}}, nil)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"chunk file does not exist","ErrorCode":0}`)

	defer test.ExpectPanic(t)
	apiChunkComplete(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestMinorFunctions(t *testing.T) {
	outputFileJson(nil, models.File{})
	sendError(nil, 0, 0, "none")
}

func testReplaceFileCall(t *testing.T, apiKey models.ApiKey, fileTarget, fileOrigin string, deleteFile bool, resultCode int, expectedResponse string) {
	t.Helper()
	const apiUrl = "/files/replace"
	const headerFileIdTarget = "id"
	const headerFileIdOrigin = "idNewContent"
	const headerDeleteFile = "deleteNewFile"
	headers := []test.Header{{}}
	if fileTarget != "" {
		headers = append(headers, test.Header{Name: headerFileIdTarget, Value: fileTarget})
	}
	if fileOrigin != "" {
		headers = append(headers, test.Header{Name: headerFileIdOrigin, Value: fileOrigin})
	}
	if deleteFile {
		headers = append(headers, test.Header{Name: headerDeleteFile, Value: "true"})
	}
	w, r := getRecorder(apiUrl, apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, resultCode)
	if expectedResponse != "" {
		test.ResponseBodyIs(t, w, expectedResponse)
	}

	defer test.ExpectPanic(t)
	apiReplaceFile(w, &paramAuthCreate{}, models.User{Id: 7}, apiKey)
}

func TestFileReplace(t *testing.T) {
	originalFile := models.File{
		Id:                 "originalfiletest",
		Name:               "old.txt",
		Size:               "1KB",
		SHA1:               "replacetest1",
		ContentType:        "text/plain",
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
		AwsBucket:          "",
		SizeBytes:          1024,
		UserId:             idUser,
		Encryption: models.EncryptionInfo{
			IsEncrypted:         false,
			IsEndToEndEncrypted: false,
			DecryptionKey:       nil,
			Nonce:               nil,
		},
	}

	newFile := models.File{
		Id:                 "newfiletest",
		Name:               "new.txt",
		Size:               "2KB",
		SHA1:               "replacetest2",
		ContentType:        "text/plain2",
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
		UserId:             idUser,
		AwsBucket:          "",
		SizeBytes:          2048,
		Encryption: models.EncryptionInfo{
			IsEncrypted:         true,
			IsEndToEndEncrypted: false,
			DecryptionKey:       []byte("key"),
			Nonce:               []byte("nonce"),
		},
	}

	e2eFile := models.File{
		Id:                 "e2eFile",
		Name:               "e2eFile",
		Size:               "1KB",
		UnlimitedDownloads: true,
		UserId:             idUser,
		UnlimitedTime:      true,
		SHA1:               "replacetest3",
		Encryption: models.EncryptionInfo{
			IsEncrypted:         true,
			IsEndToEndEncrypted: true,
		},
	}
	adminFile := models.File{
		Id:                 "adminfile",
		Name:               "old.txt",
		Size:               "1KB",
		SHA1:               "replacetest1",
		ContentType:        "text/plain",
		UnlimitedDownloads: true,
		UnlimitedTime:      true,
		AwsBucket:          "",
		SizeBytes:          1024,
		UserId:             idAdmin,
		Encryption: models.EncryptionInfo{
			IsEncrypted:         false,
			IsEndToEndEncrypted: false,
			DecryptionKey:       nil,
			Nonce:               nil,
		},
	}

	database.SaveMetaData(originalFile)
	_, ok := database.GetMetaDataById(originalFile.Id)
	test.IsEqualBool(t, ok, true)
	database.SaveMetaData(newFile)
	_, ok = database.GetMetaDataById(newFile.Id)
	test.IsEqualBool(t, ok, true)
	database.SaveMetaData(e2eFile)
	_, ok = database.GetMetaDataById(e2eFile.Id)
	test.IsEqualBool(t, ok, true)
	database.SaveMetaData(adminFile)
	_, ok = database.GetMetaDataById(adminFile.Id)
	test.IsEqualBool(t, ok, true)

	apiKey := testAuthorisation(t, "/files/replace", models.ApiPermReplace)
	testReplaceFileCall(t, apiKey, "", "invalid", false, 400, `{"Result":"error","ErrorMessage":"header id is required","ErrorCode":4}`)
	testReplaceFileCall(t, apiKey, "invalid", "", false, 400, `{"Result":"error","ErrorMessage":"header idNewContent is required","ErrorCode":4}`)
	testReplaceFileCall(t, apiKey, "invalid", originalFile.Id, false, 404, `{"Result":"error","ErrorMessage":"Invalid id provided.","ErrorCode":5}`)
	testReplaceFileCall(t, apiKey, originalFile.Id, "invalid", false, 404, `{"Result":"error","ErrorMessage":"Invalid id provided.","ErrorCode":5}`)
	testReplaceFileCall(t, apiKey, originalFile.Id, adminFile.Id, false, 401, `{"Result":"error","ErrorMessage":"No permission to duplicate this file","ErrorCode":6}`)
	testReplaceFileCall(t, apiKey, adminFile.Id, originalFile.Id, false, 401, `{"Result":"error","ErrorMessage":"No permission to replace this file","ErrorCode":6}`)
	testReplaceFileCall(t, apiKey, e2eFile.Id, originalFile.Id, false, 400, `{"Result":"error","ErrorMessage":"End-to-End encrypted files cannot be replaced","ErrorCode":17}`)
	testReplaceFileCall(t, apiKey, originalFile.Id, newFile.Id, false, 200, "")

	file, ok := database.GetMetaDataById(originalFile.Id)
	test.IsEqualBool(t, ok, true)
	test.IsEqualString(t, file.Name, newFile.Name)
	test.IsEqualString(t, file.SHA1, newFile.SHA1)
	test.IsEqualString(t, file.ContentType, newFile.ContentType)
	test.IsEqualString(t, file.AwsBucket, newFile.AwsBucket)
	test.IsEqualString(t, file.Size, newFile.Size)
	test.IsEqualInt64(t, file.SizeBytes, newFile.SizeBytes)
	test.IsEqual(t, file.Encryption, newFile.Encryption)
	_, ok = storage.GetFile(newFile.Id)
	test.IsEqualBool(t, ok, true)

	apiKey.RemovePermission(models.ApiPermDelete)
	database.SaveApiKey(apiKey)
	testReplaceFileCall(t, apiKey, originalFile.Id, newFile.Id, true, 401, `{"Result":"error","ErrorMessage":"No permission to delete original file","ErrorCode":6}`)
	testReplaceFileCall(t, apiKey, originalFile.Id, adminFile.Id, true, 401, `{"Result":"error","ErrorMessage":"No permission to duplicate this file","ErrorCode":6}`)

	apiKey.GrantPermission(models.ApiPermDelete)
	database.SaveApiKey(apiKey)
	user, _ := database.GetUser(idUser)
	user.GrantPermission(models.UserPermListOtherUploads)
	user.RemovePermission(models.UserPermDeleteOtherUploads)
	database.SaveUser(user, false)
	testReplaceFileCall(t, apiKey, originalFile.Id, adminFile.Id, true, 401, `{"Result":"error","ErrorMessage":"No permission to delete original file","ErrorCode":6}`)

	user.GrantPermission(models.UserPermDeleteOtherUploads)
	database.SaveUser(user, false)
	testReplaceFileCall(t, apiKey, originalFile.Id, adminFile.Id, true, 200, "")
	_, ok = storage.GetFile(originalFile.Id)
	test.IsEqualBool(t, ok, true)
	_, ok = storage.GetFile(adminFile.Id)
	test.IsEqualBool(t, ok, false)

	user.RemovePermission(models.UserPermDeleteOtherUploads)
	database.SaveUser(user, false)
	testReplaceFileCall(t, apiKey, originalFile.Id, newFile.Id, true, 200, "")
	_, ok = storage.GetFile(originalFile.Id)
	test.IsEqualBool(t, ok, true)
	_, ok = storage.GetFile(newFile.Id)
	test.IsEqualBool(t, ok, false)
}

func TestChunkCompleteSanitisation(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)

	dangerousCases := []struct {
		name        string
		filename    string
		contentType string
	}{
		{
			name:        "path traversal in filename",
			filename:    "../../etc/passwd",
			contentType: "text/plain",
		},
		{
			name:        "CRLF injection in filename",
			filename:    "upload.txt\r\nSet-Cookie: session=evil",
			contentType: "text/plain",
		},
		{
			name:        "null byte in filename",
			filename:    "file\x00.txt",
			contentType: "text/plain",
		},
		{
			name:        "CRLF injection in content-type",
			filename:    "upload.txt",
			contentType: "text/plain\r\nX-Injected: evil",
		},
		{
			name:        "null byte in content-type",
			filename:    "upload.txt",
			contentType: "text/plain\x00evil",
		},
	}

	for _, tc := range dangerousCases {
		t.Run(tc.name, func(t *testing.T) {
			// Write a temporary chunk file for the upload to succeed.
			chunkUUID := "sanitisetest123"
			err := os.WriteFile("test/data/chunk-"+chunkUUID, []byte("testcontent"), 0600)
			test.IsNil(t, err)

			w, r := test.GetRecorder("POST", "/api/chunk/complete", nil, []test.Header{
				{Name: "apikey", Value: apiKey.Id},
				{Name: "uuid", Value: chunkUUID},
				{Name: "filename", Value: tc.filename},
				{Name: "filesize", Value: "11"},
				{Name: "contenttype", Value: tc.contentType},
			}, nil)
			Process(w, r)
			test.IsEqualInt(t, w.Code, 200)

			// Parse the returned file metadata.
			result := struct {
				FileInfo models.FileApiOutput `json:"FileInfo"`
			}{}
			err = json.Unmarshal(w.Body.Bytes(), &result)
			test.IsNil(t, err)

			// The stored filename must not contain any dangerous sequences.
			storedName := result.FileInfo.Name
			test.IsEqualBool(t, strings.HasPrefix(storedName, ".."), false)
			test.IsEqualBool(t, strings.Contains(storedName, "\r"), false)
			test.IsEqualBool(t, strings.Contains(storedName, "\n"), false)
			test.IsEqualBool(t, strings.Contains(storedName, "\x00"), false)
		})
	}
}

func TestChunkUploadRequestCompleteSanitisation(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)

	// paramChunkUploadRequestComplete already calls both sanitisers.
	// Verify end-to-end that dangerous filenames and content-types submitted
	// through /chunk/upload-request/complete are cleaned before storage.
	p := &paramChunkUploadRequestComplete{}
	p.foundHeaders = map[string]bool{}
	p.FileName = "../../etc/passwd\r\nSet-Cookie: x=1"
	p.ContentType = "text/plain\r\nX-Evil: header"
	p.FileSize = 10
	err := p.ProcessParameter(nil)
	test.IsNil(t, err)

	test.IsEqualBool(t, strings.HasPrefix(p.FileName, ".."), false)
	test.IsEqualBool(t, strings.Contains(p.FileName, "\r"), false)
	test.IsEqualBool(t, strings.Contains(p.FileName, "\n"), false)
	test.IsEqualBool(t, strings.Contains(p.ContentType, "\r"), false)
	test.IsEqualBool(t, strings.Contains(p.ContentType, "\n"), false)
	// Sanitised values must propagate into FileHeader.
	test.IsEqualString(t, p.FileHeader.Filename, p.FileName)
	test.IsEqualString(t, p.FileHeader.ContentType, p.ContentType)
}

func TestFilesDuplicateSanitisation(t *testing.T) {
	apiKey := generateNewKey(false, idUser, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)

	const apiUrl = "/files/duplicate"

	// Path traversal in the new filename for a duplicate must be sanitised.
	w, r := getRecorder(apiUrl, apiKey.Id, []test.Header{
		{Name: "id", Value: idFileUser},
		{Name: "filename", Value: "../../etc/shadow"},
	})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	var output models.FileApiOutput
	err := json.Unmarshal(w.Body.Bytes(), &output)
	test.IsNil(t, err)
	test.IsEqualBool(t, strings.HasPrefix(output.Name, ".."), false)
	test.IsEqualBool(t, strings.Contains(output.Name, "/"), false)

	// CRLF in the duplicate filename must be stripped.
	w, r = getRecorder(apiUrl, apiKey.Id, []test.Header{
		{Name: "id", Value: idFileUser},
		{Name: "filename", Value: "file.txt\r\nX-Evil: injected"},
	})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	err = json.Unmarshal(w.Body.Bytes(), &output)
	test.IsNil(t, err)
	test.IsEqualBool(t, strings.Contains(output.Name, "\r"), false)
	test.IsEqualBool(t, strings.Contains(output.Name, "\n"), false)
}

func TestChunkCompleteSanitisationUnit(t *testing.T) {
	p := &paramChunkComplete{}
	p.foundHeaders = map[string]bool{"realsize": true}
	p.RealSize = 10
	p.FileSize = 10
	p.AllowedDownloads = 1
	p.ExpiryDays = 14
	p.ContentType = "text/plain"
	p.FileName = "../../etc/passwd\r\nSet-Cookie: x=1"

	err := p.ProcessParameter(nil)
	test.IsNil(t, err)

	// The FileHeader must receive the sanitised filename, not the raw one.
	test.IsEqualString(t, p.FileHeader.Filename, p.FileName)
	test.IsEqualBool(t, strings.HasPrefix(p.FileHeader.Filename, ".."), false)
	test.IsEqualBool(t, strings.Contains(p.FileHeader.Filename, "\r"), false)
	test.IsEqualBool(t, strings.Contains(p.FileHeader.Filename, "\n"), false)
}

const responseExpiryTooLong = `{"Result":"error","ErrorMessage":"expiry exceeds the server's maximum of 3600 seconds","ErrorCode":20}`

// setMaxExpiry sets GOKAPI_MAX_EXPIRY_SECONDS for the duration of the test
func setMaxExpiry(t *testing.T, seconds string) {
	t.Helper()
	test.IsNil(t, os.Setenv("GOKAPI_MAX_EXPIRY_SECONDS", seconds))
	configuration.Load()
	t.Cleanup(func() {
		_ = os.Unsetenv("GOKAPI_MAX_EXPIRY_SECONDS")
		configuration.Load()
	})
}

// isInSecondsFromNow returns true if timestamp is now + seconds, allowing for the time the test took
func isInSecondsFromNow(timestamp, seconds int64) bool {
	expected := time.Now().Unix() + seconds
	return timestamp >= expected-2 && timestamp <= expected
}

// createTestChunk stores a chunk with a size of 13 bytes, as if it had been uploaded
func createTestChunk(t *testing.T, uuid string) {
	t.Helper()
	err := os.WriteFile(configuration.Get().DataDir+"/chunk-"+uuid, []byte("chunktestfile"), 0600)
	test.IsNil(t, err)
}

// getFileInfo parses a response containing a models.Result
func getFileInfo(t *testing.T, w *httptest.ResponseRecorder) models.FileApiOutput {
	t.Helper()
	var result models.Result
	err := json.Unmarshal(w.Body.Bytes(), &result)
	test.IsNil(t, err)
	return result.FileInfo
}

// saveTestFile stores a file, which expires at expireAt or never if expireAt is 0
func saveTestFile(id string, expireAt int64) models.File {
	file := models.File{
		Id:                 id,
		Name:               id + "Name",
		SHA1:               "e017693e4a04a59d0b0f400fe98177fe7ee13cf7",
		ExpireAt:           expireAt,
		UnlimitedDownloads: true,
		UnlimitedTime:      expireAt == 0,
		UserId:             idSuperAdmin,
	}
	database.SaveMetaData(file)
	return file
}

func TestMaxExpiryChunkComplete(t *testing.T) {
	// The limit also applies to admins
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)
	headers := []test.Header{
		{Name: "uuid", Value: "maxexpirychunk"},
		{Name: "filename", Value: "maxexpiry.upload"},
		{Name: "filesize", Value: "13"}}

	setMaxExpiry(t, "3600")
	createTestChunk(t, "maxexpirychunk")
	for _, expiryDays := range []string{"0", "30", "100001"} {
		w, r := getRecorder("/chunk/complete", apiKey.Id, append(headers, test.Header{Name: "expiryDays", Value: expiryDays}))
		Process(w, r)
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
	}
	w, r := getRecorder("/chunk/complete", apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	file := getFileInfo(t, w)
	test.IsEqualBool(t, file.UnlimitedTime, false)
	test.IsEqualBool(t, isInSecondsFromNow(file.ExpireAt, 3600), true)

	// An expiry of exactly the limit is accepted
	setMaxExpiry(t, "86400")
	createTestChunk(t, "maxexpirychunk")
	w, r = getRecorder("/chunk/complete", apiKey.Id, append(headers, test.Header{Name: "expiryDays", Value: "1"}))
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, isInSecondsFromNow(getFileInfo(t, w).ExpireAt, 86400), true)

	// A limit longer than the default expiry of 14 days keeps the default
	setMaxExpiry(t, "2592000")
	createTestChunk(t, "maxexpirychunk")
	w, r = getRecorder("/chunk/complete", apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, isInSecondsFromNow(getFileInfo(t, w).ExpireAt, 14*24*3600), true)
}

func uploadFileWithExpiry(t *testing.T, apiKey, expiryDays string) *httptest.ResponseRecorder {
	var postValues []test.PostBody
	if expiryDays != "" {
		postValues = append(postValues, test.PostBody{Key: "expiryDays", Value: expiryDays})
	}
	body, contentType := test.FileToMultipartFormBody(t, test.HttpTestConfig{
		UploadFileName:  "test/fileupload.jpg",
		UploadFieldName: "file",
		PostValues:      postValues,
	})
	w, r := getRecorderWithBody("/files/add", apiKey, "POST", []test.Header{}, body)
	r.Header.Set("Content-Type", contentType)
	Process(w, r)
	return w
}

func TestMaxExpiryFilesAdd(t *testing.T) {
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)

	w := uploadFileWithExpiry(t, apiKey.Id, "0")
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, getFileInfo(t, w).UnlimitedTime, true)

	setMaxExpiry(t, "3600")
	for _, expiryDays := range []string{"0", "30"} {
		w = uploadFileWithExpiry(t, apiKey.Id, expiryDays)
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
	}
	w = uploadFileWithExpiry(t, apiKey.Id, "")
	test.IsEqualInt(t, w.Code, 200)
	file := getFileInfo(t, w)
	test.IsEqualBool(t, file.UnlimitedTime, false)
	test.IsEqualBool(t, isInSecondsFromNow(file.ExpireAt, 3600), true)
}

func TestMaxExpiryFilesModify(t *testing.T) {
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermEdit)
	database.SaveApiKey(apiKey)
	saveTestFile("maxExpiryModify", 0)

	setMaxExpiry(t, "3600")
	for _, expiry := range []int64{0, time.Now().Unix() + 7200} {
		w, r := getRecorder("/files/modify", apiKey.Id, []test.Header{
			{Name: "id", Value: "maxExpiryModify"},
			{Name: "expiryTimestamp", Value: strconv.FormatInt(expiry, 10)}})
		Process(w, r)
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
	}
	file, ok := database.GetMetaDataById("maxExpiryModify")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.UnlimitedTime, true)

	expiry := time.Now().Unix() + 1800
	w, r := getRecorder("/files/modify", apiKey.Id, []test.Header{
		{Name: "id", Value: "maxExpiryModify"},
		{Name: "expiryTimestamp", Value: strconv.FormatInt(expiry, 10)}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	file, ok = database.GetMetaDataById("maxExpiryModify")
	test.IsEqualBool(t, ok, true)
	test.IsEqualBool(t, file.UnlimitedTime, false)
	test.IsEqualInt64(t, file.ExpireAt, expiry)
}

func TestMaxExpiryFilesDuplicate(t *testing.T) {
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)
	saveTestFile("maxExpiryUnlimited", 0)
	saveTestFile("maxExpiryShort", time.Now().Unix()+600)

	setMaxExpiry(t, "3600")
	w, r := getRecorder("/files/duplicate", apiKey.Id, []test.Header{{Name: "id", Value: "maxExpiryUnlimited"}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 400)
	test.ResponseBodyIs(t, w, `{"Result":"error","ErrorMessage":"expiry of the original file: expiry exceeds the server's maximum of 3600 seconds, expiryDays has to be set","ErrorCode":20}`)

	for _, expiryDays := range []string{"0", "30"} {
		w, r = getRecorder("/files/duplicate", apiKey.Id, []test.Header{
			{Name: "id", Value: "maxExpiryShort"},
			{Name: "expiryDays", Value: expiryDays}})
		Process(w, r)
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
	}

	// The original's expiry is within the limit and is kept
	w, r = getRecorder("/files/duplicate", apiKey.Id, []test.Header{{Name: "id", Value: "maxExpiryShort"}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	var newFile models.FileApiOutput
	test.IsNil(t, json.Unmarshal(w.Body.Bytes(), &newFile))
	test.IsEqualBool(t, isInSecondsFromNow(newFile.ExpireAt, 600), true)

	setMaxExpiry(t, "86400")
	w, r = getRecorder("/files/duplicate", apiKey.Id, []test.Header{
		{Name: "id", Value: "maxExpiryUnlimited"},
		{Name: "expiryDays", Value: "1"}})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsNil(t, json.Unmarshal(w.Body.Bytes(), &newFile))
	test.IsEqualBool(t, newFile.UnlimitedTime, false)
	test.IsEqualBool(t, isInSecondsFromNow(newFile.ExpireAt, 86400), true)
}

func TestMaxExpiryUploadRequestComplete(t *testing.T) {
	user, ok := database.GetUser(idSuperAdmin)
	test.IsEqualBool(t, ok, true)
	fileRequest := filerequest.New(user)
	apiKey := generateNewKey(false, idSuperAdmin, "", fileRequest.Id)
	fileRequest.ApiKey = apiKey.Id
	database.SaveFileRequest(fileRequest)
	headers := []test.Header{
		{Name: "uuid", Value: "maxexpiryrequest"},
		{Name: "filename", Value: "maxexpiry.request"},
		{Name: "fileRequestId", Value: fileRequest.Id},
		{Name: "filesize", Value: "13"}}

	createTestChunk(t, "maxexpiryrequest")
	w, r := getRecorder("/uploadrequest/chunk/complete", apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, getFileInfo(t, w).UnlimitedTime, true)

	setMaxExpiry(t, "3600")
	createTestChunk(t, "maxexpiryrequest")
	w, r = getRecorder("/uploadrequest/chunk/complete", apiKey.Id, headers)
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	file := getFileInfo(t, w)
	test.IsEqualBool(t, file.UnlimitedTime, false)
	test.IsEqualBool(t, isInSecondsFromNow(file.ExpireAt, 3600), true)
}

// saveFileRequest calls /uploadrequest/save and returns the saved file request
func saveFileRequest(t *testing.T, apiKey string, headers []test.Header) (*httptest.ResponseRecorder, models.FileRequest) {
	t.Helper()
	w, r := getRecorder("/uploadrequest/save", apiKey, headers)
	Process(w, r)
	var result models.FileRequest
	if w.Code == 200 {
		test.IsNil(t, json.Unmarshal(w.Body.Bytes(), &result))
	}
	return w, result
}

func TestMaxExpiryURequestSave(t *testing.T) {
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermManageFileRequests)
	database.SaveApiKey(apiKey)

	// Without a limit, unlimited requests are allowed and stay the default
	w, fileRequest := saveFileRequest(t, apiKey.Id, []test.Header{{Name: "expiry", Value: "0"}})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualInt64(t, fileRequest.Expiry, 0)
	w, fileRequest = saveFileRequest(t, apiKey.Id, []test.Header{})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualInt64(t, fileRequest.Expiry, 0)
	unlimitedId := fileRequest.Id

	setMaxExpiry(t, "3600")
	for _, expiry := range []int64{0, time.Now().Unix() + 7200} {
		w, _ = saveFileRequest(t, apiKey.Id, []test.Header{{Name: "expiry", Value: strconv.FormatInt(expiry, 10)}})
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
		w, _ = saveFileRequest(t, apiKey.Id, []test.Header{
			{Name: "id", Value: unlimitedId},
			{Name: "expiry", Value: strconv.FormatInt(expiry, 10)}})
		test.IsEqualInt(t, w.Code, 400)
		test.ResponseBodyIs(t, w, responseExpiryTooLong)
	}
	expiry := time.Now().Unix() + 1800
	w, fileRequest = saveFileRequest(t, apiKey.Id, []test.Header{{Name: "expiry", Value: strconv.FormatInt(expiry, 10)}})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualInt64(t, fileRequest.Expiry, expiry)

	// A new request without an expiry gets the default of 14 days, reduced to the limit
	w, fileRequest = saveFileRequest(t, apiKey.Id, []test.Header{})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, isInSecondsFromNow(fileRequest.Expiry, 3600), true)

	// Editing a request without an expiry leaves its expiry unchanged
	w, fileRequest = saveFileRequest(t, apiKey.Id, []test.Header{
		{Name: "id", Value: unlimitedId},
		{Name: "name", Value: "renamed"}})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualInt64(t, fileRequest.Expiry, 0)
	test.IsEqualString(t, fileRequest.Name, "renamed")

	// A limit longer than the default expiry of 14 days keeps the default
	setMaxExpiry(t, "2592000")
	w, fileRequest = saveFileRequest(t, apiKey.Id, []test.Header{})
	test.IsEqualInt(t, w.Code, 200)
	test.IsEqualBool(t, isInSecondsFromNow(fileRequest.Expiry, 14*24*3600), true)
}

func TestMaxExpiryConfigInfo(t *testing.T) {
	apiKey := generateNewKey(true, idSuperAdmin, "", "")
	apiKey.GrantPermission(models.ApiPermUpload)
	database.SaveApiKey(apiKey)
	result := struct {
		MaxExpirySeconds int64
	}{}

	w, r := getRecorder("/info/config", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsNil(t, json.Unmarshal(w.Body.Bytes(), &result))
	test.IsEqualInt64(t, result.MaxExpirySeconds, 0)

	setMaxExpiry(t, "3600")
	w, r = getRecorder("/info/config", apiKey.Id, []test.Header{})
	Process(w, r)
	test.IsEqualInt(t, w.Code, 200)
	test.IsNil(t, json.Unmarshal(w.Body.Bytes(), &result))
	test.IsEqualInt64(t, result.MaxExpirySeconds, 3600)
}
