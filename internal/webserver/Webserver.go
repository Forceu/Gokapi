package webserver

/**
Handling of webserver and requests / uploads
*/

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	templatetext "text/template"
	"time"

	"github.com/NYTimes/gziphandler"
	"github.com/forceu/gokapi/internal/configuration"
	"github.com/forceu/gokapi/internal/configuration/database"
	"github.com/forceu/gokapi/internal/encryption"
	"github.com/forceu/gokapi/internal/environment"
	"github.com/forceu/gokapi/internal/helper"
	"github.com/forceu/gokapi/internal/logging"
	"github.com/forceu/gokapi/internal/logging/serverstats"
	"github.com/forceu/gokapi/internal/models"
	"github.com/forceu/gokapi/internal/storage"
	"github.com/forceu/gokapi/internal/storage/filerequest"
	"github.com/forceu/gokapi/internal/storage/presign"
	"github.com/forceu/gokapi/internal/thumbnail"
	"github.com/forceu/gokapi/internal/webserver/api"
	"github.com/forceu/gokapi/internal/webserver/authentication"
	"github.com/forceu/gokapi/internal/webserver/authentication/csrftoken"
	"github.com/forceu/gokapi/internal/webserver/authentication/downloadPasswordToken"
	"github.com/forceu/gokapi/internal/webserver/authentication/oauth"
	"github.com/forceu/gokapi/internal/webserver/authentication/sessionmanager"
	"github.com/forceu/gokapi/internal/webserver/authentication/tokengeneration"
	"github.com/forceu/gokapi/internal/webserver/errorHandling"
	"github.com/forceu/gokapi/internal/webserver/favicon"
	"github.com/forceu/gokapi/internal/webserver/fileupload"
	"github.com/forceu/gokapi/internal/webserver/ratelimiter"
	"github.com/forceu/gokapi/internal/webserver/sse"
	"github.com/forceu/gokapi/internal/webserver/ssl"
)

// TODO add 404 handler

// staticFolderEmbedded is the embedded version of the "static" folder
// This contains JS files, CSS, images etc
//
//go:embed web/static
var staticFolderEmbedded embed.FS

// templateFolderEmbedded is the embedded version of the "templates" folder
// This contains templates that Gokapi uses for creating the HTML output
//
//go:embed web/templates
var templateFolderEmbedded embed.FS

// wasmDownloadFile is the compiled binary of the wasm downloader
// Will be generated with go generate ./...
//
//go:embed web/main.wasm
var wasmDownloadFile embed.FS

// wasmE2EFile is the compiled binary of the wasm e2e encrypter
// Will be generated with go generate ./...
//
//go:embed web/e2e.wasm
var wasmE2EFile embed.FS

const timeOutWebserverRead = 2 * time.Hour
const timeOutWebserverWrite = 12 * time.Hour

// templateFolder contains all parsed templates
var templateFolder *template.Template

// customStaticInfo is passed to all templates, so custom CSS or JS can be embedded
var customStaticInfo customStatic

// imageExpiredPicture is sent for an expired hotlink
var imageExpiredPicture []byte

// srv is the web server that is used for this module
var srv http.Server

// Start the webserver on the port set in the config
func Start() {
	initTemplates(templateFolderEmbedded)
	webserverDir, _ := fs.Sub(staticFolderEmbedded, "web/static")
	var err error

	mux := http.NewServeMux()
	loadCustomCssJsInfo(webserverDir)
	loadExpiryImage()

	mux.Handle("/", filesystemHandler(webserverDir))
	mux.HandleFunc("/auth/token", requireLogin(handleGenerateAuthToken, false, false))
	mux.HandleFunc("/admin", requireLogin(showAdminMenu, true, false))
	mux.HandleFunc("/api/", processApi)
	mux.HandleFunc("/apiKeys", requireLogin(showApiAdmin, true, false))
	mux.HandleFunc("/changePassword", requireLogin(changePassword, true, true))
	mux.HandleFunc("/d", showDownload)
	mux.HandleFunc("/downloadFile", downloadFile)
	mux.HandleFunc("/thumbnail", downloadOGThumbnailImage)
	mux.HandleFunc("/downloadPresigned", requireLogin(downloadPresigned, false, false))
	mux.HandleFunc("/e2eSetup", requireLogin(showE2ESetup, true, false))
	mux.HandleFunc("/error", showError)
	mux.HandleFunc("/filerequests", requireLogin(showUploadRequest, true, false))
	mux.HandleFunc("/forgotpw", forgotPassword)
	mux.HandleFunc("/h/", showHotlink)
	mux.HandleFunc("/hotlink/", showHotlink) // backward compatibility
	mux.HandleFunc("/index", showIndex)
	mux.HandleFunc("/login", showLogin)
	mux.HandleFunc("/logs", requireLogin(showLogs, true, false))
	mux.HandleFunc("/logout", doLogout)
	mux.HandleFunc("/logout_auto", doLogoutAuto)
	mux.HandleFunc("/publicUpload", showPublicUpload)
	mux.HandleFunc("/uploadChunk", requireLogin(uploadChunk, false, false))
	mux.HandleFunc("/uploadStatus", requireLogin(sse.GetStatusSSE, false, false))
	mux.HandleFunc("/users", requireLogin(showUserAdmin, true, false))
	mux.Handle("/main.wasm", gziphandler.GzipHandler(http.HandlerFunc(serveDownloadWasm)))
	mux.Handle("/e2e.wasm", gziphandler.GzipHandler(http.HandlerFunc(serveE2EWasm)))
	mux.HandleFunc("/d/{id}/{filename}", redirectFromFilename)
	mux.HandleFunc("/dh/{id}/{filename}", downloadFileWithNameInUrl)

	addMuxForCustomContent(mux)

	if configuration.Get().Authentication.Method == models.AuthenticationOAuth2 {
		oauth.Init(configuration.Get().ServerUrl, configuration.Get().Authentication)
		mux.HandleFunc("/oauth-login", oauth.HandlerLogin)
		mux.HandleFunc("/oauth-callback", oauth.HandlerCallback)
		mux.HandleFunc("/oauth-logout", oauth.HandlerLogout)
	}

	fmt.Println("Binding webserver to " + configuration.Get().Port)
	srv = http.Server{
		Addr:         configuration.Get().Port,
		ReadTimeout:  timeOutWebserverRead,
		WriteTimeout: timeOutWebserverWrite,
		Handler:      mux,
	}
	infoMessage := "Webserver can be accessed at " + configuration.Get().ServerUrl + "admin\nPress CTRL+C to stop Gokapi"
	if strings.Contains(configuration.Get().ServerUrl, "127.0.0.1") {
		if configuration.Get().UseSsl {
			infoMessage = strings.Replace(infoMessage, "http://", "https://", 1)
		} else {
			infoMessage = strings.Replace(infoMessage, "https://", "http://", 1)
		}
	}
	if configuration.Get().UseSsl {
		ssl.GenerateIfInvalidCert(configuration.Get().ServerUrl, false)
		fmt.Println(infoMessage)
		err = srv.ListenAndServeTLS(ssl.GetCertificateLocations())
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	} else {
		fmt.Println(infoMessage)
		err = srv.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}
}

func filesystemHandler(webserverDir fs.FS) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/favicon") {
			handleFavicon(w, r)
			return
		}
		addCacheHeader(w)
		http.FileServer(http.FS(webserverDir)).ServeHTTP(w, r)
	}
}

func handleFavicon(w http.ResponseWriter, r *http.Request) {
	icon := favicon.GetFavicon(r.URL.Path)
	_, _ = w.Write(icon)
}

func loadExpiryImage() {
	svgTemplate, err := templatetext.ParseFS(templateFolderEmbedded, "web/templates/expired_file_svg.tmpl")
	helper.Check(err)
	var buf bytes.Buffer
	err = svgTemplate.Execute(&buf, struct {
		PublicName string
	}{PublicName: configuration.Get().PublicName})
	helper.Check(err)
	imageExpiredPicture = buf.Bytes()
}

// Shutdown closes the webserver gracefully
func Shutdown() {
	sse.Shutdown()
	err := srv.Shutdown(context.Background())
	if err != nil {
		log.Println(err)
	}
}

// Initialises the templateFolder variable by scanning through all the templates.
// If a folder "templates" exists in the main directory, it is used.
// Otherwise, templateFolderEmbedded will be used.
func initTemplates(templateFolderEmbedded embed.FS) {
	var err error

	funcMap := template.FuncMap{
		"newAdminButtonContext": newAdminButtonContext,
	}
	if helper.FolderExists("templates") {
		fmt.Println("Found folder 'templates', using local folder instead of internal template folder")
		templateFolder, err = template.New("").Funcs(funcMap).ParseGlob("templates/*.tmpl")
		helper.Check(err)
	} else {
		templateFolder, err = template.New("").Funcs(funcMap).ParseFS(templateFolderEmbedded, "web/templates/*.tmpl")
		helper.Check(err)
	}
}

// Sends a redirect HTTP output to the client. Variable url is used to redirect to ./url
func redirect(w http.ResponseWriter, r *http.Request, url string) {
	helper.RedirectRelative(w, url)
}

type redirectValues struct {
	FileId           string
	RedirectUrl      string
	Name             string
	Size             string
	PublicName       string
	BaseUrl          string
	PasswordRequired bool
}

// Handling of /id/?/? - used when filename shall be displayed, will redirect to the regular download URL
func redirectFromFilename(w http.ResponseWriter, r *http.Request) {
	addNoCacheHeader(w)
	id := r.PathValue("id")
	file, ok := storage.GetFile(id)
	if !ok {
		redirect(w, r, "../../error")
		return
	}

	config := configuration.Get()
	err := templateFolder.ExecuteTemplate(w, "redirect_filename", redirectValues{
		FileId:           id,
		RedirectUrl:      "d",
		Name:             file.Name,
		Size:             file.Size,
		PublicName:       config.PublicName,
		BaseUrl:          config.ServerUrl,
		PasswordRequired: file.PasswordHash != ""})
	helper.CheckIgnoreTimeout(err)
}

// Handling of /main.wasm
func serveDownloadWasm(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Cache-Control", "public, max-age=100800") // 2 days
	w.Header().Set("Content-Type", "application/wasm")
	file, err := wasmDownloadFile.ReadFile("web/main.wasm")
	helper.Check(err)
	_, _ = w.Write(file)
}

// Handling of /e2e.wasm
func serveE2EWasm(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Cache-Control", "public, max-age=100800") // 2 days
	w.Header().Set("Content-Type", "application/wasm")
	file, err := wasmE2EFile.ReadFile("web/e2e.wasm")
	helper.Check(err)
	_, _ = w.Write(file)
}

// Handling of /logout
func doLogout(w http.ResponseWriter, r *http.Request) {
	authentication.Logout(w, r)
}

// Handling of /logout_auto
// Displayed when another tab logs out
func doLogoutAuto(w http.ResponseWriter, r *http.Request) {
	err := templateFolder.ExecuteTemplate(w, "logout", genericView{RedirectUrl: configuration.Get().RedirectUrl,
		PublicName:    configuration.Get().PublicName,
		CustomContent: customStaticInfo})
	helper.CheckIgnoreTimeout(err)
}

// Handling of /index and redirecting to globalConfig.RedirectUrl
func showIndex(w http.ResponseWriter, r *http.Request) {
	err := templateFolder.ExecuteTemplate(w, "index", genericView{RedirectUrl: configuration.Get().RedirectUrl,
		PublicName:    configuration.Get().PublicName,
		CustomContent: customStaticInfo})
	helper.CheckIgnoreTimeout(err)
}

func handleGenerateAuthToken(w http.ResponseWriter, r *http.Request) {
	user, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	permString := r.Header.Get("permission")
	var permission models.ApiPermission
	for _, perm := range strings.Split(permString, ",") {
		perm = strings.TrimSpace(perm)
		if perm == "" {
			continue
		}
		parsedPerm, errParsing := models.ApiPermissionFromString(perm)
		if errParsing != nil {
			http.Error(w, "Invalid permission", http.StatusBadRequest)
			return
		}
		permission = permission | parsedPerm
	}
	token, expiry, err := tokengeneration.Generate(user, permission)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	_, _ = w.Write([]byte("{\"key\":\"" + token + "\",\"expiry\":" + strconv.FormatInt(expiry, 10) + "}"))
}

// Handling of /changePassword
func changePassword(w http.ResponseWriter, r *http.Request) {
	var errMessage string
	user, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	if !user.ResetPassword {
		redirect(w, r, "admin")
		return
	}
	err = r.ParseForm()
	if err != nil {
		fmt.Println("Invalid form data sent to server for /changePassword")
		fmt.Println(err)
		errMessage = "Invalid form data sent"
	} else {
		var ok bool
		var pwHash string

		pw := r.PostForm.Get("newpw")
		csrf := r.PostForm.Get("csrf-token")
		pwHash, ok, err = validateNewPassword(r, pw, user, csrf)
		if err != nil {
			errMessage = firstLetterUpper(err.Error())
		}
		if ok {
			user.Password = pwHash
			user.ResetPassword = false
			database.SaveUser(user, false)
			redirect(w, r, "admin")
			return
		}
	}
	config := configuration.Get()
	err = templateFolder.ExecuteTemplate(w, "changepw",
		genericView{PublicName: config.PublicName,
			MinPasswordLength: configuration.GetEnvironment().MinLengthPassword,
			ErrorMessage:      errMessage,
			CustomContent:     customStaticInfo,
			CsrfToken:         csrftoken.Generate(w, csrftoken.TypeLogin)})
	helper.CheckIgnoreTimeout(err)
}

// validateNewPassword validates the new password and returns the new password hash if the password is valid.
// If the password is not valid, it returns an error message and an empty string.
// If the password is valid, it returns the hash as a string and true.
func validateNewPassword(r *http.Request, newPassword string, user models.User, userCsrfToken string) (string, bool, error) {
	if len(newPassword) == 0 {
		return user.Password, false, nil
	}
	if !csrftoken.IsValid(r, csrftoken.TypeLogin, userCsrfToken) {
		return "", false, errors.New("form was not submitted completely")
	}
	if len(newPassword) < configuration.GetEnvironment().MinLengthPassword {
		return "", false, errors.New("password is too short")
	}
	isSame, _ := configuration.VerifyPassword(newPassword, user.Password, "")
	if isSame {
		return "", false, errors.New("new password has to be different from the old password")
	}
	newPasswordHash := configuration.HashPassword(newPassword, false, "")
	return newPasswordHash, true, nil
}

func firstLetterUpper(s string) string {
	if len(s) == 0 {
		return s
	}
	return strings.ToUpper(string(s[0])) + s[1:]
}

// Handling of /error
func showError(w http.ResponseWriter, r *http.Request) {

	displayedError := errorHandling.Get(r)

	if r.URL.Query().Has("e2e") {
		displayedError.ErrorId = errorHandling.TypeE2ECipher
		displayedError.IsGeneric = true
		displayedError.CardWidth = "25rem"
	}

	err := templateFolder.ExecuteTemplate(w, "error", genericView{
		ErrorId:           displayedError.ErrorId,
		ErrorCardWidth:    displayedError.CardWidth,
		IsGenericError:    displayedError.IsGeneric,
		ErrorTitle:        displayedError.Title,
		ErrorMessage:      displayedError.Message,
		ErrorOauthMessage: displayedError.OAuthProviderMessage,
		PublicName:        configuration.Get().PublicName,
		CustomContent:     customStaticInfo})
	helper.CheckIgnoreTimeout(err)
}

// Handling of /forgotpw
func forgotPassword(w http.ResponseWriter, r *http.Request) {
	err := templateFolder.ExecuteTemplate(w, "forgotpw", genericView{
		PublicName:    configuration.Get().PublicName,
		CustomContent: customStaticInfo})
	helper.CheckIgnoreTimeout(err)
}

// Handling of /filerequest
func showUploadRequest(w http.ResponseWriter, r *http.Request) {
	userId, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	view := (&AdminView{}).convertGlobalConfig(ViewFileRequests, userId)

	if !view.ActiveUser.HasPermissionCreateFileRequests() {
		redirect(w, r, "admin")
		return
	}
	err = templateFolder.ExecuteTemplate(w, "uploadreq", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /api
// If the user is authenticated, this menu lists all uploads and enables uploading new files
func showApiAdmin(w http.ResponseWriter, r *http.Request) {
	userId, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	view := (&AdminView{}).convertGlobalConfig(ViewAPI, userId)

	if configuration.GetEnvironment().DisableApiMenu && !view.ActiveUser.IsAdmin() {
		redirect(w, r, "admin")
		return
	}

	err = templateFolder.ExecuteTemplate(w, "api", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /users
// If user is authenticated, this menu lists all users
func showUserAdmin(w http.ResponseWriter, r *http.Request) {
	userId, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	view := (&AdminView{}).convertGlobalConfig(ViewUsers, userId)
	if !view.ActiveUser.HasPermissionManageUsers() || configuration.Get().Authentication.Method == models.AuthenticationDisabled {
		redirect(w, r, "admin")
		return
	}
	err = templateFolder.ExecuteTemplate(w, "users", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /api/
func processApi(w http.ResponseWriter, r *http.Request) {
	api.Process(w, r)
}

// Handling of /login
// Shows a login form. If not authenticated, client needs to wait for three seconds.
// If correct, a new session is created and the user is redirected to the admin menu
func showLogin(w http.ResponseWriter, r *http.Request) {
	_, ok, err := authentication.IsAuthenticated(w, r)
	if err != nil {
		errorHandling.RedirectToErrorPage(w, r, "Unable to log in", "The following error was raised: "+err.Error(), errorHandling.WidthDefault)
		return
	}
	if ok {
		redirect(w, r, "admin")
		return
	}
	if configuration.Get().Authentication.Method == models.AuthenticationHeader {
		errorHandling.RedirectToErrorPage(w, r, "Unauthorised",
			"No login information was sent from the authentication provider.", errorHandling.WidthDefault)
		return
	}
	if configuration.Get().Authentication.Method == models.AuthenticationOAuth2 {
		// If user clicked logout, force consent
		if r.URL.Query().Has("consent") {
			redirect(w, r, "oauth-login?consent=true")
		} else {
			redirect(w, r, "oauth-login")
		}
		return
	}
	err = r.ParseForm()
	if err != nil {
		fmt.Println("Invalid form data sent to server for /login")
		fmt.Println(err)
		return
	}
	user := r.PostForm.Get("username")
	pw := r.PostForm.Get("password")
	csfr := r.PostForm.Get("csrf-token")
	failedLogin := false
	failedCsrf := false
	if pw != "" && user != "" {
		ip := logging.GetIpAddress(r)
		if !ratelimiter.WaitOnLogin(r.Context(), ip) {
			http.Error(w, "Too many attempts. Please try again later.", http.StatusTooManyRequests)
			return
		}
		retrievedUser, validCredentials, validCsfr := authentication.IsCorrectUsernameAndPassword(r, user, pw, csfr)
		if validCredentials {
			logging.LogValidLogin(retrievedUser.Name)
			sessionmanager.CreateSession(w, false, 0, retrievedUser.Id, 0)
			redirect(w, r, "admin")
			return
		}
		if validCsfr {
			logging.LogInvalidLogin(ip)
		}
		failedCsrf = !validCsfr
		failedLogin = true
	}
	err = templateFolder.ExecuteTemplate(w, "login", LoginView{
		IsFailedLogin: failedLogin,
		IsFailedCsfr:  failedCsrf,
		User:          user,
		IsAdminView:   false,
		PublicName:    configuration.Get().PublicName,
		CustomContent: customStaticInfo,
		CsrfToken:     csrftoken.Generate(w, csrftoken.TypeLogin),
	})
	helper.CheckIgnoreTimeout(err)
}

// LoginView contains variables for the login template
type LoginView struct {
	IsFailedLogin  bool
	IsFailedCsfr   bool
	IsAdminView    bool
	IsDownloadView bool
	User           string
	PublicName     string
	CsrfToken      string
	CustomContent  customStatic
}

func formatAvailability(expiryUnix int64) string {
	now := time.Now().UTC()
	expiry := time.Unix(expiryUnix, 0).UTC()

	if expiry.Before(now) {
		return "expired"
	}

	diff := expiry.Sub(now)

	minute := time.Minute
	hour := time.Hour
	day := 24 * hour
	week := 7 * day
	month := 4 * week

	switch {
	case diff >= month:
		m := int(diff / month)
		return pluralize(m, "month")
	case diff >= week:
		w := int(diff / week)
		return pluralize(w, "week")
	case diff >= day:
		d := int(diff / day)
		return pluralize(d, "day")
	case diff >= hour:
		h := int(diff / hour)
		return pluralize(h, "hour")
	default:
		m := int(diff / minute)
		if m < 1 {
			m = 1
		}
		return pluralize(m, "minute")
	}
}

func pluralize(value int, unit string) string {
	if value == 1 {
		return fmt.Sprintf("1 %s", unit)
	}
	return fmt.Sprintf("%d %ss", value, unit)
}

// Handling of /d
// Checks if a file exists for the submitted ID
// If it exists, a download form is shown, or a password needs to be entered.
func showDownload(w http.ResponseWriter, r *http.Request) {
	addNoCacheHeader(w)
	if !ratelimiter.WaitOnFileId(r.Context(), logging.GetIpAddress(r)) {
		http.Error(w, "Too many attempts", http.StatusTooManyRequests)
		return
	}
	keyId := queryUrl(w, r, "id", errorHandling.TypeFileNotFound)
	file, ok := storage.GetFile(keyId)
	if !ok || file.IsFileRequest() {
		redirect(w, r, "error")
		return
	}

	config := configuration.Get()

	ogThumbnailURL := path.Join(config.ServerUrl, "thumbnail") + "?id=" + keyId

	view := DownloadView{
		Name:               file.Name,
		Size:               file.Size,
		Id:                 file.Id,
		IsDownloadView:     true,
		EndToEndEncryption: file.Encryption.IsEndToEndEncrypted,
		PublicName:         config.PublicName,
		BaseUrl:            config.ServerUrl,
		IsFailedLogin:      false,
		UsesHttps:          configuration.UsesHttps(),
		AvailableForString: formatAvailability(file.ExpireAt),
		OGThumbnailURL:     ogThumbnailURL,
		CustomContent:      customStaticInfo,
	}

	if file.RequiresClientDecryption() {
		view.ClientSideDecryption = true
		if !file.Encryption.IsEndToEndEncrypted {
			cipher, err := encryption.GetCipherFromFile(file.Encryption)
			helper.Check(err)
			view.Cipher = base64.StdEncoding.EncodeToString(cipher)
		}
	}

	if file.PasswordHash != "" && !isValidPwCookie(r, file) {
		_ = r.ParseForm()
		enteredPassword := r.PostForm.Get("password")
		if enteredPassword == "" {
			view.IsPasswordView = true
			err := templateFolder.ExecuteTemplate(w, "download_password", view)
			helper.CheckIgnoreTimeout(err)
			return
		}

		ip := logging.GetIpAddress(r)
		if !ratelimiter.WaitOnDownloadPassword(r.Context(), ip) {
			http.Error(w, "Too many attempts. Please try again later.", http.StatusTooManyRequests)
			return
		}

		isValid, isLegacy := configuration.VerifyPassword(enteredPassword, file.PasswordHash, configuration.Get().Authentication.SaltFiles)
		if isValid {
			// Migrate legacy passwords to the new format
			// Will be removed in the future
			if isLegacy {
				file.PasswordHash = configuration.HashPassword(enteredPassword, false, "")
				database.SaveMetaData(file)
			}
			writeFilePwCookie(w, file)
			// redirect so that there is no post data to be resent if user refreshes page
			redirect(w, r, "d?id="+file.Id)
			return
		}
		view.IsFailedLogin = true
		view.IsPasswordView = true
		err := templateFolder.ExecuteTemplate(w, "download_password", view)
		helper.CheckIgnoreTimeout(err)
		return
	}

	err := templateFolder.ExecuteTemplate(w, "download", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /h/ and /hotlink/
// Hotlinks an image or returns a static error image if image has expired
func showHotlink(w http.ResponseWriter, r *http.Request) {
	hotlinkId := strings.Replace(r.URL.Path, "/hotlink/", "", 1)
	hotlinkId = strings.Replace(hotlinkId, "/h/", "", 1)
	addNoCacheHeader(w)
	file, ok := storage.GetFileByHotlink(hotlinkId)
	if !ok || file.IsFileRequest() {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(imageExpiredPicture)
		return
	}
	validFile := storage.ServeFile(file, w, r, false, true, false, true)
	if !validFile {
		// Only called if the file has already expired during the expiry check of storage.ServeFile()
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write(imageExpiredPicture)
		return
	}
}

// Checks if a file is associated with the GET parameter from the current URL
func queryUrl(w http.ResponseWriter, r *http.Request, keyword string, errorType int) string {
	keys, ok := r.URL.Query()[keyword]
	if !ok || len(keys[0]) < environment.MinLengthId {
		errorHandling.RedirectGenericErrorPage(w, r, errorType)
		return ""
	}
	return keys[0]
}

// Handling of /admin
// If user is authenticated, this menu lists all uploads and enables uploading new files
func showAdminMenu(w http.ResponseWriter, r *http.Request) {
	user, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}

	config := configuration.Get()
	if config.Encryption.Level == encryption.EndToEndEncryption {
		e2einfo := database.GetEnd2EndInfo(user.Id)
		if !e2einfo.HasBeenSetUp() {
			redirect(w, r, "e2eSetup")
			return
		}
	}

	view := (&AdminView{}).convertGlobalConfig(ViewMain, user)
	if len(configuration.GetEnvironment().ActiveDeprecations) > 0 {
		if user.IsSuperAdmin() {
			view.ShowDeprecationNotice = true
		}
	}

	err = templateFolder.ExecuteTemplate(w, "admin", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /logs
// If user is authenticated, this menu shows the stored logs
func showLogs(w http.ResponseWriter, r *http.Request) {
	user, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	view := (&AdminView{}).convertGlobalConfig(ViewLogs, user)
	if !view.ActiveUser.HasPermissionManageLogs() {
		redirect(w, r, "admin")
		return
	}
	err = templateFolder.ExecuteTemplate(w, "logs", view)
	helper.CheckIgnoreTimeout(err)
}

func showE2ESetup(w http.ResponseWriter, r *http.Request) {
	if configuration.Get().Encryption.Level != encryption.EndToEndEncryption {
		redirect(w, r, "admin")
		return
	}

	user, err := authentication.GetUserFromRequest(r)
	if err != nil {
		panic(err)
	}
	e2einfo := database.GetEnd2EndInfo(user.Id)
	err = templateFolder.ExecuteTemplate(w, "e2esetup", e2ESetupView{
		HasBeenSetup:  e2einfo.HasBeenSetUp(),
		PublicName:    configuration.Get().PublicName,
		CustomContent: customStaticInfo})
	helper.CheckIgnoreTimeout(err)
}

// DownloadView contains parameters for the download template
type DownloadView struct {
	Name                 string
	Size                 string
	Id                   string
	Cipher               string
	PublicName           string
	BaseUrl              string
	IsFailedLogin        bool
	IsAdminView          bool
	IsDownloadView       bool
	IsPasswordView       bool
	ClientSideDecryption bool
	EndToEndEncryption   bool
	UsesHttps            bool
	CustomContent        customStatic
	AvailableForString   string
	OGThumbnailURL       string
}

type e2ESetupView struct {
	IsAdminView    bool
	IsDownloadView bool
	HasBeenSetup   bool
	PublicName     string
	CustomContent  customStatic
}

// AdminView contains parameters for all admin-related pages
type AdminView struct {
	Items                 []models.FileApiOutput
	ApiKeys               []models.ApiKey
	Users                 []userInfo
	FileRequests          []models.FileRequest
	ActiveUser            models.User
	UserMap               map[int]*models.User
	ServerUrl             string
	PublicName            string
	IsAdminView           bool
	IsDownloadView        bool
	IsApiView             bool
	IsLogoutAvailable     bool
	IsUserTabAvailable    bool
	EndToEndEncryption    bool
	IncludeFilename       bool
	IsInternalAuth        bool
	ShowApiMenu           bool
	ShowDeprecationNotice bool
	MaxFileSize           int
	ActiveView            int
	ChunkSize             int
	MaxParallelUploads    int
	MinLengthPassword     int
	FileRequestMaxFiles   int
	FileRequestMaxSize    int
	TotalFiles            int
	CpuLoad               int
	MemoryUsagePercent    int
	DiskUsagePercent      int
	DataServed            int64
	Uptime                int64
	TimeNow               int64
	TrafficSince          int64
	MemoryUsage           uint64
	MemoryTotal           uint64
	DiskUsage             uint64
	DiskTotal             uint64
	TotalTraffic          uint64

	CustomContent customStatic
}

// getUserMap needs to return the map with pointers; otherwise template cannot call
// functions associated with it
func getUserMap() map[int]*models.User {
	result := make(map[int]*models.User)
	users := database.GetAllUsers()
	for _, user := range users {
		result[user.Id] = &user
	}
	return result
}

const (
	// ViewMain is the identifier for the main menu
	ViewMain = iota
	// ViewLogs is the identifier for the log viewer menu
	ViewLogs
	// ViewAPI is the identifier for the API menu
	ViewAPI
	// ViewUsers is the identifier for the user management menu
	ViewUsers
	// ViewFileRequests is the identifier for the file request menu
	ViewFileRequests
)

// Converts the globalConfig variable to an AdminView struct to pass the infos to
// the admin template
func (u *AdminView) convertGlobalConfig(view int, user models.User) *AdminView {
	var metaDataList []models.FileApiOutput
	var apiKeyList []models.ApiKey

	config := configuration.Get()
	u.IsInternalAuth = config.Authentication.Method == models.AuthenticationInternal
	u.ActiveUser = user
	u.UserMap = getUserMap()
	u.CustomContent = customStaticInfo
	switch view {
	case ViewMain:
		for _, element := range database.GetAllMetadata() {
			if element.UserId != user.Id && !user.HasPermissionListOtherUploads() {
				continue
			}
			fileInfo, err := element.ToFileApiOutput(config.ServerUrl, config.IncludeFilename)
			helper.Check(err)
			metaDataList = append(metaDataList, fileInfo)
		}
		metaDataList = sortMetaDataApi(metaDataList)
	case ViewAPI:
		for _, apiKey := range database.GetAllApiKeys() {
			// Double-checking if the owner of the API key exists
			// If the user was manually deleted from the database, this could lead to a crash
			// in the API view
			_, ok := u.UserMap[apiKey.UserId]
			if !ok {
				continue
			}
			if !apiKey.IsSystemKey && !apiKey.IsUploadRequestKey() {
				if apiKey.UserId == user.Id || user.HasPermissionManageApi() {
					apiKeyList = append(apiKeyList, apiKey)
				}
			}
		}
		apiKeyList = sortApiKeys(apiKeyList)
	case ViewLogs:
		u.TotalFiles = serverstats.GetTotalFiles()
		u.Uptime = serverstats.GetUptime()
		u.TotalTraffic, u.TrafficSince = serverstats.GetCurrentTraffic()
		_, u.MemoryUsage, u.MemoryTotal, u.MemoryUsagePercent = serverstats.GetMemoryInfo()
		_, u.DiskUsage, u.DiskTotal, u.DiskUsagePercent = serverstats.GetDiskInfo()
		u.CpuLoad = serverstats.GetCpuUsage()
	case ViewUsers:
		uploadCounts := storage.GetUploadCounts()
		u.Users = make([]userInfo, 0)
		for _, userEntry := range database.GetAllUsers() {
			userWithUploads := userInfo{
				UploadCount: uploadCounts[userEntry.Id],
				User:        userEntry,
			}
			// Otherwise the user is not shown as online, if /users is opened as first page
			if userEntry.Id == user.Id {
				userWithUploads.User.LastOnline = time.Now().Unix()
			}
			u.Users = append(u.Users, userWithUploads)
		}
	case ViewFileRequests:
		if !user.IsAdmin() {
			u.FileRequestMaxFiles = configuration.GetEnvironment().MaxFilesGuestUpload
			u.FileRequestMaxSize = configuration.GetEnvironment().MaxSizeGuestUploadMb
		}
		for _, fileRequest := range filerequest.GetAll() {
			// Double-checking if the owner of the file request exists
			// If the user was manually deleted from the database, this could lead to a crash
			// in the file request view
			_, ok := u.UserMap[fileRequest.UserId]
			if !ok {
				continue
			}
			if fileRequest.UserId != user.Id && !user.HasPermissionListOtherUploads() {
				continue
			}
			fileRequest.Files = sortMetaData(fileRequest.Files)
			u.FileRequests = append(u.FileRequests, fileRequest)
		}
	}

	showApiMenu := true
	if configuration.GetEnvironment().DisableApiMenu {
		showApiMenu = user.IsAdmin()
	}

	u.ServerUrl = config.ServerUrl
	u.Items = metaDataList
	u.PublicName = config.PublicName
	u.ApiKeys = apiKeyList
	u.TimeNow = time.Now().Unix()
	u.IsAdminView = true
	u.ActiveView = view
	u.MaxFileSize = config.MaxFileSizeMB
	u.IsLogoutAvailable = authentication.IsLogoutAvailable()
	u.ShowApiMenu = showApiMenu
	u.IsUserTabAvailable = config.Authentication.Method != models.AuthenticationDisabled
	u.EndToEndEncryption = config.Encryption.Level == encryption.EndToEndEncryption
	u.MaxParallelUploads = config.MaxParallelUploads
	u.ChunkSize = config.ChunkSize
	u.IncludeFilename = config.IncludeFilename
	return u
}

// sortMetaDataApi arranges the provided array so that Fies are sorted by the most recent upload first and if that is equal,
// then by most time remaining first. If that is equal, then sort by ID.
func sortMetaDataApi(input []models.FileApiOutput) []models.FileApiOutput {
	sort.Slice(input[:], func(i, j int) bool {
		if input[i].UploadDate != input[j].UploadDate {
			return input[i].UploadDate > input[j].UploadDate
		}
		if input[i].ExpireAt != input[j].ExpireAt {
			return input[i].ExpireAt > input[j].ExpireAt
		}
		return input[i].Id > input[j].Id
	})
	return input
}

// sortMetaData arranges the provided array so that Fies are sorted by the most recent upload first then sort by ID.
// Currently only used for the files of File Requests, all others use sortMetaDataApi
func sortMetaData(input []models.File) []models.File {
	sort.Slice(input[:], func(i, j int) bool {
		if input[i].UploadDate != input[j].UploadDate {
			return input[i].UploadDate > input[j].UploadDate
		}
		return input[i].Id > input[j].Id
	})
	return input
}

// sortApiKeys arranges the provided array so that API keys are sorted by most recent usage first and if that is equal
// then by ID
func sortApiKeys(input []models.ApiKey) []models.ApiKey {
	sort.Slice(input[:], func(i, j int) bool {
		if input[i].LastUsed != input[j].LastUsed {
			return input[i].LastUsed > input[j].LastUsed
		}
		return input[i].Id < input[j].Id
	})
	return input
}

type userInfo struct {
	UploadCount int
	User        models.User
}

// Handling of /publicUpload
func showPublicUpload(w http.ResponseWriter, r *http.Request) {
	addNoCacheHeader(w)
	fileRequestId := queryUrl(w, r, "id", errorHandling.TypeInvalidFileRequest)
	request, ok := filerequest.Get(fileRequestId)
	if !ok {
		errorHandling.RedirectGenericErrorPage(w, r, errorHandling.TypeInvalidFileRequest)
		return
	}
	if !request.IsUnlimitedTime() && request.Expiry < time.Now().Unix() {
		errorHandling.RedirectGenericErrorPage(w, r, errorHandling.TypeInvalidFileRequest)
		return
	}
	if !request.IsUnlimitedFiles() && request.UploadedFiles >= request.MaxFiles {
		errorHandling.RedirectGenericErrorPage(w, r, errorHandling.TypeInvalidFileRequest)
		return
	}
	apiKey := queryUrl(w, r, "key", errorHandling.TypeInvalidFileRequest)
	if subtle.ConstantTimeCompare([]byte(request.ApiKey), []byte(apiKey)) != 1 {
		errorHandling.RedirectGenericErrorPage(w, r, errorHandling.TypeInvalidFileRequest)
		return
	}

	config := configuration.Get()

	view := publicUploadView{
		PublicName:    config.PublicName,
		ChunkSize:     config.ChunkSize,
		MaxServerSize: config.MaxFileSizeMB,
		FileRequest:   &request,
		CustomContent: customStaticInfo,
	}

	err := templateFolder.ExecuteTemplate(w, "publicUpload", view)
	helper.CheckIgnoreTimeout(err)
}

// Handling of /uploadChunk
// If the user is authenticated, this parses the uploaded chunk and stores it
func uploadChunk(w http.ResponseWriter, r *http.Request) {
	maxUpload := int64(configuration.Get().MaxFileSizeMB) * 1024 * 1024
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	if r.ContentLength > maxUpload {
		responseError(w, storage.ErrorFileTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	_, err := fileupload.ProcessNewChunk(w, r, false, "", maxUpload)
	responseError(w, err)
}

// Outputs an error in json format if err!=nil
func responseError(w http.ResponseWriter, err error) {
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, "{\"Result\":\"error\",\"ErrorMessage\":\""+err.Error()+"\"}")
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			log.Println(err)
		}
	}
}

// Handling of /dh/?/?
// Hotlinks a file and has the filename in the URL
func downloadFileWithNameInUrl(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	serveFile(id, false, w, r)
}

// Handling of /downloadFile
// Outputs the file to the user and reduces the download remaining count for the file
func downloadFile(w http.ResponseWriter, r *http.Request) {
	id := queryUrl(w, r, "id", errorHandling.TypeFileNotFound)
	serveFile(id, true, w, r)
}

type inMemoryResponseWriter struct {
	buf       *bytes.Buffer
	headerMap http.Header
}

func (i *inMemoryResponseWriter) Header() http.Header {
	return i.headerMap
}

func (i *inMemoryResponseWriter) Write(b []byte) (int, error) {
	return i.buf.Write(b)
}

func (i *inMemoryResponseWriter) WriteHeader(_ int) {
	// noop
}

func newInMemoryResponseWriter() *inMemoryResponseWriter {
	return &inMemoryResponseWriter{
		buf:       &bytes.Buffer{},
		headerMap: make(http.Header),
	}
}

// Handling of /thumbnail
// Outputs the thumbnail file to the user if it is an image but scales it down
func downloadOGThumbnailImage(w http.ResponseWriter, r *http.Request) {
	id := queryUrl(w, r, "id", errorHandling.TypeFileNotFound)

	addNoCacheHeader(w)
	savedFile, ok := storage.GetFile(id)

	supportedThumbnailContentTypes := []string{
		"image/jpeg",
		"image/jpg",
		"image/png",
	}

	if savedFile.SizeBytes > 20*1024*1024 || !slices.Contains(supportedThumbnailContentTypes, savedFile.ContentType) {
		// TODO no image
		return
	}

	wInMem := newInMemoryResponseWriter()

	if !ok || savedFile.IsFileRequest() {
		redirectOnIncorrectId(w, r, "../../error")
		return
	}
	if savedFile.PasswordHash != "" {
		if !(isValidPwCookie(r, savedFile)) {
			redirect(w, r, "../../d?id="+savedFile.Id)
			return
		}
	}
	storage.ServeFile(savedFile, wInMem, r, true, false, false)

	err := thumbnail.ProcessMinify(wInMem.buf, w)

	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("could not load thumbnail image"))
		return
	}

	w.Header().Set("Content-Type", "image/jpeg")
}

// Handling of /downloadPresigned
// Outputs the file to the user and reduces the download remaining count for the file, if requested
func downloadPresigned(w http.ResponseWriter, r *http.Request) {
	addNoCacheHeader(w)
	presignKey, ok := r.URL.Query()["key"]
	if !ok {
		responseError(w, storage.ErrorInvalidPresign)
		return
	}
	presignedUrl, ok := presign.Get(presignKey[0])
	if !ok {
		responseError(w, storage.ErrorInvalidPresign)
		return
	}
	files := make([]models.File, 0)
	for _, file := range presignedUrl.FileIds {
		storedFile, ok := storage.GetFile(file)
		if !ok {
			responseError(w, storage.ErrorFileNotFound)
			return
		}
		files = append(files, storedFile)
	}
	presign.Delete(presignedUrl.Id)

	if len(files) == 1 {
		file := files[0]
		forceDecryption := file.Encryption.IsEncrypted && !file.Encryption.IsEndToEndEncrypted
		storage.ServeFile(file, w, r, true, false, forceDecryption, false)
		return
	}
	storage.ServeFilesAsZip(files, presignedUrl.Filename, w, r)
}

func serveFile(id string, isRootUrl bool, w http.ResponseWriter, r *http.Request) {
	addNoCacheHeader(w)
	if !ratelimiter.WaitOnFileId(r.Context(), logging.GetIpAddress(r)) {
		http.Error(w, "Too many attempts", http.StatusTooManyRequests)
		return
	}
	savedFile, ok := storage.GetFile(id)

	if !ok || savedFile.IsFileRequest() {
		if isRootUrl {
			redirect(w, r, "error")
		} else {
			redirect(w, r, "../../error")
		}
		return
	}
	if savedFile.PasswordHash != "" {
		if !(isValidPwCookie(r, savedFile)) {
			if isRootUrl {
				redirect(w, r, "d?id="+savedFile.Id)
			} else {
				redirect(w, r, "../../d?id="+savedFile.Id)
			}
			return
		}
	}
	validFile := storage.ServeFile(savedFile, w, r, true, true, false, true)
	if !validFile {
		// Only called if the file has already expired during the expiry check of storage.ServeFile()
		if isRootUrl {
			redirect(w, r, "error")
		} else {
			redirect(w, r, "../../error")
		}
		return
	}
}

func requireLogin(next http.HandlerFunc, isUiCall, isPwChangeView bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		addNoCacheHeader(w)
		user, isLoggedIn, err := authentication.IsAuthenticated(w, r)
		if err != nil {
			errorHandling.RedirectToErrorPage(w, r, "Unable to log in", "The following error was raised: "+err.Error(), errorHandling.WidthDefault)
			return
		}
		if isLoggedIn {
			if user.ResetPassword && isUiCall && configuration.Get().Authentication.Method == models.AuthenticationInternal {
				if !isPwChangeView {
					redirect(w, r, "changePassword")
					return
				}
			}
			r = authentication.SetUserInRequest(r, user)
			next.ServeHTTP(w, r)
			return
		}
		if !isUiCall {
			w.WriteHeader(http.StatusUnauthorized)
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			_, _ = io.WriteString(w, "{\"Result\":\"error\",\"ErrorMessage\":\"Not authenticated\"}")
			return
		}
		redirect(w, r, "login")
	}
}

type adminButtonContext struct {
	CurrentFile models.FileApiOutput
	ActiveUser  *models.User
}

// Used internally in templates to create buttons with user context
func newAdminButtonContext(file models.FileApiOutput, user models.User) adminButtonContext {
	return adminButtonContext{CurrentFile: file, ActiveUser: &user}
}

// Write a cookie if the user has entered a correct password for a password-protected file
func writeFilePwCookie(w http.ResponseWriter, file models.File) {
	http.SetCookie(w, &http.Cookie{
		Name:     "p" + file.Id,
		Value:    downloadPasswordToken.Generate(file.Id),
		Expires:  time.Now().Add(5 * time.Minute),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// Checks if a cookie contains the correct token for a password-protected file
func isValidPwCookie(r *http.Request, file models.File) bool {
	cookie, err := r.Cookie("p" + file.Id)
	if err != nil {
		return false
	}
	return downloadPasswordToken.IsValid(cookie.Value, file.Id)
}

// Adds a header to disable external caching
func addNoCacheHeader(w http.ResponseWriter) {
	w.Header().Set("cdn-cache-control", "no-store, no-cache")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store, no-cache")
	w.Header().Set("cache-control", "no-store, no-cache")
	w.Header().Set("Pragma", "no-cache")
}

func addCacheHeader(w http.ResponseWriter) {
	w.Header().Set("cdn-cache-control", "public, max-age=36000")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "public, max-age=36000")
	w.Header().Set("cache-control", "public, max-age=36000")
}

// A view containing parameters for a generic template
type genericView struct {
	IsAdminView       bool
	IsDownloadView    bool
	IsGenericError    bool
	PublicName        string
	RedirectUrl       string
	ErrorTitle        string
	ErrorMessage      string
	ErrorOauthMessage string
	CsrfToken         string
	ErrorCardWidth    string
	ErrorId           int
	MinPasswordLength int
	CustomContent     customStatic
}

// A view containing parameters for an oauth error
type oauthErrorView struct {
	IsAdminView          bool
	IsDownloadView       bool
	PublicName           string
	IsAuthDenied         bool
	ErrorGenericMessage  string
	ErrorProvidedName    string
	ErrorProvidedMessage string
	CustomContent        customStatic
}

// A view containing parameters for the public upload page
type publicUploadView struct {
	IsAdminView    bool
	IsDownloadView bool
	PublicName     string
	ChunkSize      int
	MaxServerSize  int
	CustomContent  customStatic
	FileRequest    *models.FileRequest
}
