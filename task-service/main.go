package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"log"
	"context"
	"github.com/redis/go-redis/v9"

	"github.com/golang-jwt/jwt/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	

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

func tokenValid(token string) bool {

	value, err := rdb.Get(ctx, "blacklist:" + token).Result()

	if err == nil && value == "revoked" {
		return false
	}

	return true
}


type Task struct{
	Id int `json:"id"`
	Done bool `json:"done"`
	Title string `json:"title"`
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
	fmt.Println("Task connected to Redis!")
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

	// Open the database connection pool
	var err error
	db, err = sql.Open("postgres", dsn)
	if err != nil {
		log.Fatalf("Error opening database: %v", err)
	}

	// Ping the database to make sure its responding
	if err = db.Ping(); err != nil {
		log.Fatalf("Database is unreachable: %v", err)
	}

	// Create our tasks table automatically if it doesn't exist yet
	
	query := `
	CREATE TABLE IF NOT EXISTS tasks (
		id SERIAL PRIMARY KEY,
		title TEXT NOT NULL,
		username TEXT NOT NULL,
		done BOOLEAN NOT NULL DEFAULT false
	);`
	

	_, err = db.Exec(query)
	if err != nil {
		log.Fatalf("Error creating tasks table: %v", err)
	}

	fmt.Println("Successfully connected to PostgreSQL and verified tables!")
}

func main(){
	initDB()
	initRedis()

	otelEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if otelEndpoint == "" {
		otelEndpoint = "jaeger:4317"
	}

	tp, err := InitTracer("task-service", otelEndpoint)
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

	
	http.Handle("/tasks", otelhttp.NewHandler(http.HandlerFunc(tasksHandler), "HTTP /tasks"))

	fmt.Println("Task Service is starting on port 8081...")

	if err := http.ListenAndServe(":8081", nil); err != nil {
		panic(err)
	}


}

func tasksHandler(w http.ResponseWriter, r *http.Request) {
		authorized := r.Header.Get("Authorization")

		if authorized == ""{
			http.Error(w, "Token does not exist", http.StatusUnauthorized)
			return
		}

		parts := strings.Split(authorized, " ")

		if len(parts) != 2 || parts[0] != "Bearer" {
			http.Error(w, "Invalid Authorization Format", http.StatusUnauthorized)
			return
		}

		tokenString := parts[1]

		val := tokenValid(tokenString)

		if val == false {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		token, err := jwt.Parse(tokenString, func(token *jwt.Token) (interface{}, error) {
    	 	if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
        		return nil, fmt.Errorf("unexpected signing method")
    		}

    return getJWTKey(), nil
		})

		if err != nil {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		if !token.Valid {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		var username string
		if claims, ok := token.Claims.(jwt.MapClaims); ok {
			if subValue, exists := claims["sub"].(string); exists {
				username = subValue
			}
		}

		if username == "" {
			http.Error(w, "Invalid token claims", http.StatusUnauthorized)
			return
		}
		
		//---------------------------------------------------------------
		// HANDLES GET
		
		if r.Method == http.MethodGet {
			// Query all tasks where username matches the token's subject
			query := `SELECT id, title, done FROM tasks WHERE username = $1`
			rows, err := db.QueryContext(r.Context(), query, username)
			if err != nil {
				log.Printf("Database query failed: %v", err)
				http.Error(w, "Internal server error", http.StatusInternalServerError)
				return
			}
			defer rows.Close()

			tasks := []Task{}
			for rows.Next() {
				var t Task
				if err := rows.Scan(&t.Id, &t.Title, &t.Done); err != nil {
					log.Printf("Row scan failed: %v", err)
					http.Error(w, "Internal server error", http.StatusInternalServerError)
					return
				}
				tasks = append(tasks, t)
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(tasks)
			return
		}

		//----------------------------------------------------------------
		// HANDLES POST
		if r.Method == http.MethodPost{
			var task Task

			err := json.NewDecoder(r.Body).Decode(&task)
			if err != nil {
				http.Error(w, "Invalid JSON payload: "+err.Error(), http.StatusBadRequest)
				return
			}

			insertQuery := `INSERT INTO tasks (username, done, title) VALUES ($1, $2, $3)`
			_, err = db.ExecContext(r.Context(), insertQuery, username, task.Done, task.Title)

			if err != nil {
				http.Error(w, "Invalid JSON payload: "+err.Error(), http.StatusBadRequest)
				return
			}

			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]string{"message": "Task created successfully"})
			return
		}

		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		
	}
