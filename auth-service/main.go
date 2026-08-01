package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
	"log"
	"github.com/golang-jwt/jwt/v5"
	"os"
	"golang.org/x/crypto/bcrypt"
	"context"
	"github.com/redis/go-redis/v9"
	"strings"
	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	_ "github.com/lib/pq"
)
var db *sql.DB
var rdb *redis.Client
var ctx = context.Background()

func getJWTKey() []byte {
    secret := os.Getenv("JWT_SECRET")
    if secret == "" {
        return []byte("temporary_local_development_fallback_key")
    }
    return []byte(secret)
}


func initRedis() {
	redisHost := os.Getenv("REDIS_HOST")
	if redisHost == "" {
		redisHost = "localhost:6379"
	}

	rdb = redis.NewClient(&redis.Options{
		Addr: redisHost,
	})

	_, err := rdb.Ping(ctx).Result()
	if err != nil {
		log.Fatalf("Failed to connect to Redis: %v", err)
	}
	fmt.Println("Auth connected to Redis!")
}

func initDB(){
	host := os.Getenv("DB_HOST")
	port := os.Getenv("DB_PORT")
	user := os.Getenv("DB_USER")
	password := os.Getenv("DB_PASSWORD")
	dbname := os.Getenv("DB_NAME")

	dsn := fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=disable",
		host, port, user, password, dbname,
	)

	// Open the database connection 
	var err error
	db, err = sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("Error opening database: %v", err)
	}

	// Ping the database to make sure it's responding
	if err = db.Ping(); err != nil {
		log.Fatalf("Database is unreachable: %v", err)
	}

	// 5. Create our user table automatically if it doesn't exist yet
	query := `
	CREATE TABLE IF NOT EXISTS users (
    	id SERIAL PRIMARY KEY,
    	username VARCHAR(50) UNIQUE NOT NULL,
    	password_hash TEXT NOT NULL,
    	created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
	);`
	

	_, err = db.Exec(query)
	if err != nil {
		log.Fatalf("Error creating tasks table: %v", err)
	}

	fmt.Println("Successfully connected to PostgreSQL and verified tables!")
}


type LoginRequest struct{
	Username string `json:"username"`
	Password string `json:"password"`
}

type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

type RefreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}



func main() {

	initDB()
	initRedis()
	otelEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if otelEndpoint == "" {
		otelEndpoint = "jaeger:4317"
	}

	tp, err := InitTracer("auth-service", otelEndpoint)
	if err != nil {
		log.Printf("Failed to init tracer: %v", err)
	} else {
		defer func() {
			if err := tp.Shutdown(ctx); err != nil {
				log.Printf("Error shutting down tracer provider: %v", err)
			}
		}()
	}

	// 1. Prometheus Metrics Endpoint
	http.Handle("/metrics", promhttp.Handler())

	// 2. OpenTelemetry Instrumented Routes
	http.Handle("/login", otelhttp.NewHandler(http.HandlerFunc(loginHandler), "POST /login"))
	http.Handle("/register", otelhttp.NewHandler(http.HandlerFunc(registerHandler), "POST /register"))
	http.Handle("/refresh", otelhttp.NewHandler(http.HandlerFunc(refreshHandler), "POST /refresh"))
	http.Handle("/logout", otelhttp.NewHandler(http.HandlerFunc(logoutHandler), "POST /logout"))
	
	
	

	fmt.Println("Auth Service is starting on port 8080...")
	
	// This keeps the server running and listening on port 8080
	if err := http.ListenAndServe(":8080", nil); err != nil {
		panic(err)
	}
}

func loginHandler(w http.ResponseWriter, r *http.Request) {

    if r.Method != http.MethodPost {
        http.Error(w, "Method not allowed. Use POST.", http.StatusMethodNotAllowed)
        return
    }

    var ask LoginRequest
    err := json.NewDecoder(r.Body).Decode(&ask)
    if err != nil {
        http.Error(w, "Incorrect JSON format", http.StatusBadRequest)
        return
    }

    query := `SELECT password_hash FROM users WHERE username = $1`
    var storedHash string
    err = db.QueryRow(query, ask.Username).Scan(&storedHash)
    if err != nil {
        if err == sql.ErrNoRows {
            http.Error(w, "Invalid credentials", http.StatusUnauthorized)
            return
        }
        log.Printf("Database query error: %v", err)
        http.Error(w, "Internal server error", http.StatusInternalServerError)
        return
    }

    if CheckPasswordHash(ask.Password, storedHash) {
        tokenString, err := generation(ask.Username)
        if err != nil {
            http.Error(w, "Failed to generate token", http.StatusInternalServerError)
            return
        }

        id := uuid.New().String()
        erro := rdb.Set(ctx, "refresh:"+id, ask.Username, time.Hour*168).Err()
        if erro != nil {
            http.Error(w, "Failed to save refresh token", http.StatusInternalServerError)
            return
        }

        w.Header().Set("Content-Type", "application/json") // Fixed header
        w.WriteHeader(http.StatusOK)
        json.NewEncoder(w).Encode(TokenResponse{
            AccessToken:  tokenString,
            RefreshToken: id,
        })
        return
    }

    // Fixed
    http.Error(w, "Invalid credentials", http.StatusUnauthorized)
	}

	func registerHandler(w http.ResponseWriter, r *http.Request) {

			if r.Method != http.MethodPost {
				http.Error(w, "Method not allowed. Use POST.", http.StatusMethodNotAllowed)
				return	
			}

			var ask LoginRequest
			// Decode if its a proper json into ask
			err := json.NewDecoder(r.Body).Decode(&ask)

			if err != nil {
				http.Error(w, "Incorrect JSON format", http.StatusBadRequest)
				return
			}

			hash, err := HashPassword(ask.Password)
			if err != nil {
        		http.Error(w, "Failed to process password", http.StatusInternalServerError)
        		return
    		}

			query := `INSERT INTO users (username, password_hash) VALUES ($1,$2)`

			_ , err = db.Exec(query, ask.Username, hash)

			if err != nil {
       		 	http.Error(w, "Username already exists or database error", http.StatusConflict)
        		return
    		}
			w.WriteHeader(http.StatusCreated)
   			json.NewEncoder(w).Encode(map[string]string{"message": "User created successfully"})
			
		}
	
	func refreshHandler(w http.ResponseWriter, r *http.Request) {

		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed. Use POST.", http.StatusMethodNotAllowed)
			return
		}

		var req RefreshRequest

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RefreshToken == "" {
			http.Error(w, "Invalid request body", http.StatusBadRequest)
			return
		}

		// Get the username
		user , err := rdb.Get(ctx, "refresh:"+req.RefreshToken).Result()

		if err != nil {
				http.Error(w, "Failed to revoke token", http.StatusInternalServerError)
				return
		}
		//Delete token
		rdb.Del(ctx, "refresh:"+req.RefreshToken)

		newAccessToken, err := generation(user)

		if err != nil {
			http.Error(w, "Failed to generate access token", http.StatusInternalServerError)
			return
		}

		newRefreshToken := uuid.New().String()
		err = rdb.Set(ctx, "refresh:"+newRefreshToken, user, 7*24*time.Hour).Err()
		if err != nil {
			http.Error(w, "Failed to save new refresh token", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  newAccessToken,
			RefreshToken: newRefreshToken,
		})

	}
	
	func logoutHandler(w http.ResponseWriter, r *http.Request){

			if r.Method != http.MethodPost {
				http.Error(w, "Method not allowed. Use POST.", http.StatusMethodNotAllowed)
				return	
			}

			authHeader := r.Header.Get("Authorization")

			if authHeader == "" {
				http.Error(w, "Missing Authorization header", http.StatusBadRequest)
				return
			}

			tokenString := strings.TrimPrefix(authHeader, "Bearer ")

			err := rdb.Set(ctx, "blacklist:"+tokenString, "revoked", 15*time.Minute).Err()

			if err != nil {
				http.Error(w, "Failed to revoke token", http.StatusInternalServerError)
				return
			}

			var req RefreshRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.RefreshToken != "" {
				rdb.Del(ctx, "refresh:"+req.RefreshToken)
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"message": "Logged out successfully"}`))

	}

func generation(user string) (string, error){

	claim := make(jwt.MapClaims)

	claim["sub"] = user
	claim["exp"] = time.Now().Add(15 * time.Minute).Unix()
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claim)

	tokenString, err := token.SignedString(getJWTKey())

	if err != nil{
		return "", err
	}

	return tokenString, nil

	
}

func HashPassword(password string) (string, error) {
	// GenerateFromPassword
	bytes, err := bcrypt.GenerateFromPassword([]byte(password), 13)
	if err != nil {
		return "", err
	}
	return string(bytes), nil
}


func CheckPasswordHash(password, hash string) bool {
    err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
    return err == nil
}


