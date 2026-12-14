package main

import (
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"main/controllers"
	"main/database"
	"main/entity"
	"main/middleware"
	"net/http"
	"os"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/gorilla/mux"
	_ "github.com/jinzhu/gorm/dialects/mysql"
	"github.com/rs/cors"
	"golang.org/x/crypto/bcrypt"
)

// gzipResponseWriter wraps http.ResponseWriter to provide gzip compression
type gzipResponseWriter struct {
	io.Writer
	http.ResponseWriter
}

func (w gzipResponseWriter) Write(b []byte) (int, error) {
	return w.Writer.Write(b)
}

// gzipMiddleware compresses responses with gzip if the client supports it
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Check if client accepts gzip
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}

		// Set gzip headers
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length") // Content length changes with compression

		gz := gzip.NewWriter(w)
		defer gz.Close()

		gzw := gzipResponseWriter{Writer: gz, ResponseWriter: w}
		next.ServeHTTP(gzw, r)
	})
}

// cacheMiddleware adds Cache-Control headers to GET responses
func cacheMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			// Don't cache authenticated/user-specific responses
			if strings.HasPrefix(r.URL.Path, "/auth/") ||
				strings.HasPrefix(r.URL.Path, "/user/") ||
				strings.HasPrefix(r.URL.Path, "/coach/") ||
				strings.HasPrefix(r.URL.Path, "/admin/") ||
				strings.HasPrefix(r.URL.Path, "/public/") {
				w.Header().Set("Cache-Control", "no-store")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=300, stale-while-revalidate=60")
			}
		}
		next.ServeHTTP(w, r)
	})
}

func main() {
	if err := middleware.CheckConfig(); err != nil {
		log.Fatal(err)
	}
	initDB()
	handleRequests()
}

func initDB() {
	dbHost := os.Getenv("DB_HOST")
	dbUser := os.Getenv("DB_USER")
	dbPassword := os.Getenv("DB_PASSWORD")
	dbName := os.Getenv("DB_NAME")
	if dbHost == "" {
		dbHost = "godockerDB"
	}
	if dbUser == "" {
		dbUser = "root"
	}
	if dbName == "" {
		dbName = "techniques"
	}

	// Set up the database configuration
	config := &database.Config{
		ServerName: dbHost,
		User:       dbUser,
		Hash:       dbPassword,
		DB:         dbName,
	}

	// Get the connection string and connect to the database
	connectionString := database.GetConnectionString(*config)
	err := database.Connect(connectionString)
	if err != nil {
		fmt.Printf("Connection problem to SQL: %v\n", err)
		return
	}

	// Run migration to ensure the DB schema is up to date
	if err := database.Migrate(&entity.Technique{}); err != nil {
		fmt.Printf("Migration failed: %v\n", err)
		return
	}

	// Migrate new auth tables
	database.Connector.AutoMigrate(
		&entity.Club{},
		&entity.User{},
		&entity.Belt{},
		&entity.Competition{},
		&entity.QuizResult{},
		&entity.CoachStudent{},
		&entity.License{},
		&entity.VerificationToken{},
		&entity.MergeLog{},
		&entity.CompetitionPhoto{},
	)

	// Widen competitions.date column for multi-day events
	database.Connector.Exec("ALTER TABLE competitions MODIFY date VARCHAR(50) NOT NULL")

	// Seed last_seen_at from the login history we already have, so the admin
	// activity stats don't reset to zero when last_seen_at is introduced.
	database.Connector.Exec("UPDATE users SET last_seen_at = last_login_at WHERE last_seen_at IS NULL AND last_login_at IS NOT NULL")

	// Clubs from before approval existed are public. The column default covers
	// them when it is added, this covers any row that still came out empty.
	database.Connector.Exec("UPDATE clubs SET status = 'approved' WHERE status IS NULL OR status = ''")

	// An admin runs JudoQuiz and belongs to no club; a club's own admins are its
	// coaches. Accounts that were made admin while in a club leave it here.
	if res := database.Connector.Exec("UPDATE users SET club_id = NULL, club_status = '' WHERE role = 'admin' AND (club_id IS NOT NULL OR club_status <> '')"); res.Error == nil && res.RowsAffected > 0 {
		log.Printf("Removed %d admin account(s) from their club: admins belong to no club", res.RowsAffected)
	}

	// Backfill TV tokens for clubs that don't have one yet
	var clubsWithoutToken []entity.Club
	database.Connector.Where("tv_token IS NULL OR tv_token = ''").Find(&clubsWithoutToken)
	for _, c := range clubsWithoutToken {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err == nil {
			token := hex.EncodeToString(buf)
			database.Connector.Model(&entity.Club{}).Where("id = ?", c.ID).Update("tv_token", token)
		}
	}

	// Seed default admin if none exists
	var count int
	database.Connector.Model(&entity.User{}).Where("role = ?", "admin").Count(&count)
	if count == 0 {
		adminEmail := os.Getenv("ADMIN_EMAIL")
		adminPass := os.Getenv("ADMIN_PASSWORD")
		if adminEmail == "" || adminPass == "" {
			log.Println("ADMIN_EMAIL and ADMIN_PASSWORD env vars required to create admin")
			return
		}
		hash, _ := bcrypt.GenerateFromPassword([]byte(adminPass), bcrypt.DefaultCost)
		admin := entity.User{
			Email:         adminEmail,
			PasswordHash:  string(hash),
			Name:          "Admin",
			Role:          "admin",
			EmailVerified: true,
		}
		database.Connector.Create(&admin)
		log.Printf("Default admin created: %s", adminEmail)
	}
}

// noListingFS wraps a http.FileSystem so http.FileServer cannot render a
// directory index. Opening a directory reports "not found", which the file
// server turns into a plain 404.
type noListingFS struct {
	fs http.FileSystem
}

func (n noListingFS) Open(name string) (http.File, error) {
	f, err := n.fs.Open(name)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if info.IsDir() {
		f.Close()
		return nil, os.ErrNotExist
	}
	return f, nil
}

func handleRequests() {
	port := os.Getenv("PORT")

	// Default port is 8787 if not set
	if port == "" {
		port = "8787"
	}

	// Print the port number
	fmt.Println("Starting server on port:", port)

	// Create a new router
	myRouter := mux.NewRouter().StrictSlash(true)

	// Editing the technique and kata catalogue is admin-only. These routes used
	// to sit on the public router, so anyone on the internet could create,
	// change or delete techniques. Keep them registered before the public reads
	// and keep the reads pinned to GET, so a write can never fall through to a
	// read handler.
	catalogueAdmin := myRouter.NewRoute().Subrouter()
	catalogueAdmin.Use(middleware.AuthMiddleware)
	catalogueAdmin.Use(middleware.RequireRole("admin"))
	catalogueAdmin.HandleFunc("/technique", controllers.CreateTechnique).Methods("POST")
	catalogueAdmin.HandleFunc("/technique/{id}", controllers.DeleteTechniqueById).Methods("DELETE")
	catalogueAdmin.HandleFunc("/technique/{id}", controllers.UpdateTechniqueById).Methods("PUT")
	catalogueAdmin.HandleFunc("/kata", controllers.CreateKataTechnique).Methods("POST")

	// Public read routes
	myRouter.HandleFunc("/", homePage)
	myRouter.HandleFunc("/techniques", controllers.GetAllTechniques).Methods("GET")
	myRouter.HandleFunc("/technique/{id}", controllers.GetTechniqueById).Methods("GET")
	myRouter.HandleFunc("/kata", controllers.GetAllKataTechniques).Methods("GET")

	// Public TV slideshow endpoint (no auth, token-gated)
	myRouter.HandleFunc("/public/tvshow/{token}/photos", controllers.PublicTVShowPhotos).Methods("GET")

	// Public auth routes, rate limited (see middleware/ratelimit.go) so they
	// can't be used to guess passwords or to flood an inbox and our email quota.
	// Limits are generous enough for a club sharing one wifi address.
	loginAuth := myRouter.NewRoute().Subrouter()
	loginAuth.Use(
		middleware.LimitByIP("login", 60, 15*time.Minute),
		middleware.LimitByEmail("login", 8, 15*time.Minute, true), // per address and client
	)
	loginAuth.HandleFunc("/auth/login", controllers.Login).Methods("POST")

	// These send an email: also cap how often one address can be mailed.
	mailAuth := myRouter.NewRoute().Subrouter()
	mailAuth.Use(
		middleware.LimitByIP("mail", 30, time.Hour),
		middleware.LimitByEmail("mail", 5, time.Hour, false), // per address, all clients
	)
	mailAuth.HandleFunc("/auth/register", controllers.Register).Methods("POST")
	mailAuth.HandleFunc("/auth/resend-verification", controllers.ResendVerification).Methods("POST")
	mailAuth.HandleFunc("/auth/forgot-password", controllers.ForgotPassword).Methods("POST")

	tokenAuth := myRouter.NewRoute().Subrouter()
	tokenAuth.Use(middleware.LimitByIP("token", 60, 15*time.Minute))
	tokenAuth.HandleFunc("/auth/verify-email", controllers.VerifyEmail).Methods("GET")
	tokenAuth.HandleFunc("/auth/confirm-password", controllers.ConfirmPasswordChange).Methods("GET")
	tokenAuth.HandleFunc("/auth/reset-password", controllers.ResetPassword).Methods("POST")
	tokenAuth.HandleFunc("/auth/accept-invite", controllers.AcceptInvite).Methods("POST")
	tokenAuth.HandleFunc("/auth/accept-club-invite", controllers.AcceptClubInvite).Methods("GET")

	// Protected routes - any authenticated user
	protected := myRouter.PathPrefix("").Subrouter()
	protected.Use(middleware.AuthMiddleware)
	protected.HandleFunc("/auth/me", controllers.GetMe).Methods("GET")
	protected.HandleFunc("/user/clubs", controllers.GetAllClubsForUser).Methods("GET")
	protected.HandleFunc("/user/join-club", controllers.UserJoinClub).Methods("POST")
	protected.HandleFunc("/user/leave-club", controllers.UserLeaveClub).Methods("POST")
	protected.HandleFunc("/user/apply-club", controllers.ApplyForClub).Methods("POST")
	protected.HandleFunc("/user/club-coaches", controllers.GetMyClubCoaches).Methods("GET")
	protected.HandleFunc("/user/club-competitions", controllers.GetMyClubCompetitions).Methods("GET")
	protected.HandleFunc("/user/club-stats", controllers.GetMyClubStats).Methods("GET")
	protected.HandleFunc("/user/club-competitions-full", controllers.GetMyClubCompetitionsFull).Methods("GET")
	protected.HandleFunc("/user/club-member/{id}", controllers.GetClubMemberProfile).Methods("GET")
	protected.HandleFunc("/user/licenses", controllers.AddLicense).Methods("POST")
	protected.HandleFunc("/user/licenses/{id}", controllers.DeleteLicense).Methods("DELETE")
	protected.HandleFunc("/user/profile", controllers.UpdateProfile).Methods("PUT")
	protected.HandleFunc("/user/change-password", controllers.RequestPasswordChange).Methods("PUT")
	protected.HandleFunc("/user/upload-photo", controllers.UploadPhoto).Methods("POST")
	protected.HandleFunc("/user/belts", controllers.AddBelt).Methods("POST")
	protected.HandleFunc("/user/belts/{id}", controllers.UpdateBelt).Methods("PUT")
	protected.HandleFunc("/user/belts/{id}", controllers.DeleteBelt).Methods("DELETE")
	protected.HandleFunc("/user/competitions", controllers.AddCompetition).Methods("POST")
	protected.HandleFunc("/user/competitions/{id}", controllers.DeleteCompetition).Methods("DELETE")
	protected.HandleFunc("/user/quiz-results", controllers.SaveQuizResult).Methods("POST")
	protected.HandleFunc("/user/quiz-results", controllers.GetUserQuizResults).Methods("GET")
	protected.HandleFunc("/user/competitions/{id}/photos", controllers.UploadCompetitionPhoto).Methods("POST")
	protected.HandleFunc("/user/competitions/{id}/photos", controllers.ListCompetitionPhotos).Methods("GET")
	protected.HandleFunc("/user/club-event-photos", controllers.UploadClubEventPhoto).Methods("POST")
	protected.HandleFunc("/user/club-event-photos", controllers.ListClubEventPhotos).Methods("GET")
	protected.HandleFunc("/user/photos/{id}", controllers.UserDeletePhoto).Methods("DELETE")

	// Coach + Admin routes
	coachRoutes := myRouter.PathPrefix("/coach").Subrouter()
	coachRoutes.Use(middleware.AuthMiddleware)
	coachRoutes.Use(middleware.RequireRole("coach", "admin"))
	coachRoutes.HandleFunc("/students", controllers.GetStudents).Methods("GET")
	coachRoutes.HandleFunc("/students/{id}", controllers.GetStudentProfile).Methods("GET")
	coachRoutes.HandleFunc("/competitions", controllers.GetClubCompetitions).Methods("GET")
	coachRoutes.HandleFunc("/club-stats", controllers.GetClubStats).Methods("GET")
	coachRoutes.HandleFunc("/competitions", controllers.CreateCoachCompetition).Methods("POST")
	coachRoutes.HandleFunc("/competitions/{id}/result", controllers.UpdateCompetitionResult).Methods("PUT")
	coachRoutes.HandleFunc("/competitions/{id}/category", controllers.UpdateCompetitionCategory).Methods("PUT")
	coachRoutes.HandleFunc("/competitions/{id}/weight-class", controllers.UpdateCompetitionWeightClass).Methods("PUT")
	coachRoutes.HandleFunc("/competitions/{id}", controllers.DeleteCompetitionEntry).Methods("DELETE")
	coachRoutes.HandleFunc("/competitions/update-event", controllers.UpdateCompetitionEvent).Methods("PUT")
	coachRoutes.HandleFunc("/competitions/delete-event", controllers.DeleteCompetitionEvent).Methods("POST")
	coachRoutes.HandleFunc("/competitions/restore-event", controllers.RestoreCompetitionEvent).Methods("POST")
	coachRoutes.HandleFunc("/students/{id}/belts", controllers.CoachAddBelt).Methods("POST")
	coachRoutes.HandleFunc("/students/{id}/belts/{beltId}", controllers.CoachUpdateBelt).Methods("PUT")
	coachRoutes.HandleFunc("/students/{id}/belts/{beltId}", controllers.CoachDeleteBelt).Methods("DELETE")
	coachRoutes.HandleFunc("/students/{id}/competitions", controllers.CoachAddCompetition).Methods("POST")
	coachRoutes.HandleFunc("/students/{id}/competitions/{compId}", controllers.CoachDeleteCompetition).Methods("DELETE")
	coachRoutes.HandleFunc("/students/{id}/profile", controllers.CoachUpdateStudentProfile).Methods("PUT")
	coachRoutes.HandleFunc("/students/{id}/invite", controllers.InviteStudent).Methods("POST")
	coachRoutes.HandleFunc("/coaches/{id}/licenses", controllers.CoachAddLicense).Methods("POST")
	coachRoutes.HandleFunc("/coaches/{id}/licenses/{licId}", controllers.CoachDeleteLicense).Methods("DELETE")
	coachRoutes.HandleFunc("/available-students", controllers.GetAvailableStudents).Methods("GET")
	coachRoutes.HandleFunc("/add-student", controllers.CoachAddStudent).Methods("POST")
	coachRoutes.HandleFunc("/create-student", controllers.CoachCreateStudent).Methods("POST")
	coachRoutes.HandleFunc("/remove-student/{id}", controllers.CoachRemoveStudent).Methods("DELETE")
	coachRoutes.HandleFunc("/club-coaches", controllers.GetClubCoaches).Methods("GET")
	coachRoutes.HandleFunc("/club-coaches/{id}", controllers.GetCoachProfile).Methods("GET")
	coachRoutes.HandleFunc("/clubs", controllers.GetAllClubsPublic).Methods("GET")
	coachRoutes.HandleFunc("/create-club", controllers.CoachCreateClub).Methods("POST")
	coachRoutes.HandleFunc("/join-club", controllers.CoachJoinClub).Methods("POST")
	coachRoutes.HandleFunc("/club-requests", controllers.GetClubRequests).Methods("GET")
	coachRoutes.HandleFunc("/approve-coach/{id}", controllers.ApproveCoach).Methods("PUT")
	coachRoutes.HandleFunc("/reject-coach/{id}", controllers.RejectCoach).Methods("PUT")
	coachRoutes.HandleFunc("/photos/pending", controllers.ListPendingPhotos).Methods("GET")
	coachRoutes.HandleFunc("/photos/{id}/approve", controllers.ApprovePhoto).Methods("PUT")
	coachRoutes.HandleFunc("/photos/{id}", controllers.CoachDeletePhoto).Methods("DELETE")

	// Admin-only routes
	adminRoutes := myRouter.PathPrefix("/admin").Subrouter()
	adminRoutes.Use(middleware.AuthMiddleware)
	adminRoutes.Use(middleware.RequireRole("admin"))
	adminRoutes.HandleFunc("/dashboard", controllers.AdminDashboard).Methods("GET")
	adminRoutes.HandleFunc("/create-coach", controllers.AdminCreateCoach).Methods("POST")
	adminRoutes.HandleFunc("/coaches", controllers.GetAllCoaches).Methods("GET")
	adminRoutes.HandleFunc("/users", controllers.GetAllUsers).Methods("GET")
	adminRoutes.HandleFunc("/users/{id}/role", controllers.UpdateUserRole).Methods("PUT")
	adminRoutes.HandleFunc("/users/{id}/email", controllers.UpdateUserEmail).Methods("PUT")
	adminRoutes.HandleFunc("/users/{id}/club", controllers.UpdateUserClub).Methods("PUT")
	adminRoutes.HandleFunc("/users/{id}/resend-verification", controllers.AdminResendVerification).Methods("POST")
	adminRoutes.HandleFunc("/users/{id}", controllers.DeleteUser).Methods("DELETE")
	adminRoutes.HandleFunc("/coach-students", controllers.AssignStudentToCoach).Methods("POST")
	adminRoutes.HandleFunc("/coach-students/{id}", controllers.RemoveStudentFromCoach).Methods("DELETE")
	adminRoutes.HandleFunc("/invite-to-club", controllers.AdminInviteToClub).Methods("POST")
	adminRoutes.HandleFunc("/merge-preview", controllers.MergePreview).Methods("POST")
	adminRoutes.HandleFunc("/merge-users", controllers.MergeUsers).Methods("POST")
	adminRoutes.HandleFunc("/clubs", controllers.GetAllClubs).Methods("GET")
	adminRoutes.HandleFunc("/clubs", controllers.CreateClub).Methods("POST")
	adminRoutes.HandleFunc("/clubs/{id}", controllers.GetClubDetails).Methods("GET")
	adminRoutes.HandleFunc("/clubs/{id}", controllers.DeleteClub).Methods("DELETE")
	adminRoutes.HandleFunc("/club-applications", controllers.GetClubApplications).Methods("GET")
	adminRoutes.HandleFunc("/clubs/{id}/approve", controllers.ApproveClub).Methods("PUT")
	adminRoutes.HandleFunc("/clubs/{id}/reject", controllers.RejectClub).Methods("PUT")

	// Serve uploaded photos. Individual files stay reachable by URL, but the
	// folder itself must not list every photo (including ones still waiting
	// for approval).
	myRouter.PathPrefix("/uploads/").Handler(http.StripPrefix("/uploads/", http.FileServer(noListingFS{http.Dir("/app/uploads")})))

	// CORS configuration
	c := cors.New(cors.Options{
		AllowedOrigins:   []string{"*"},
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Authorization", "Content-Type"},
		AllowCredentials: true,
	})

	// Apply middleware: CORS + gzip compression + cache headers
	handler := c.Handler(gzipMiddleware(cacheMiddleware(myRouter)))

	// Start the server
	log.Fatal(http.ListenAndServe(":"+port, handler))
}

func homePage(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "Hi judoka!\nWelcome to the HomePage of judo techniques! ")
	fmt.Fprintf(w, "\nTo get all techniques, visit this endpoint: /techniques")
}
