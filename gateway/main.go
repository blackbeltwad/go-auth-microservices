package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"time"

	"github.com/redis/go-redis/v9"
)

var rdb *redis.Client
var ctx = context.Background()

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
	fmt.Println("Gateway connected to Redis!")
}

func rateLimiter(next http.HandlerFunc, maxReqs int64, windowDuration time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {

		//  Get the client IP safely
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			// Fallback if IP has no port (e.g., during direct proxies)
			ip = r.RemoteAddr
		}

		key := "rate:" + ip

		//  Use a Redis Pipeline for atomic Execution
		
		pipe := rdb.TxPipeline()
		incr := pipe.Incr(ctx, key)
		pipe.Expire(ctx, key, windowDuration) // Safe to call: if TTL is already set, Redis handles it

		_, err = pipe.Exec(ctx)
		if err != nil {
			log.Printf("Redis error: %v", err)
			//  if Redis fails, allow the request so the API doesn't break
			next.ServeHTTP(w, r)
			return
		}

		value := incr.Val()

		// Reject if limit 
		if value > maxReqs {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error": "Rate limit exceeded. Try again in a minute."}`))
			return
		}

		next.ServeHTTP(w, r)

	}
}

func main(){
	initRedis()

	authURLStr := os.Getenv("AUTH_SERVICE_URL")
	taskURLStr := os.Getenv("TASK_SERVICE_URL")

	// Set safe fallbacks for local running
	if authURLStr == "" {
		authURLStr = "http://localhost:8080"
	}
	if taskURLStr == "" {
		taskURLStr = "http://localhost:8081"
	}

	//  Parse the URLs safely
	targetLogin, err := url.Parse(authURLStr)
	if err != nil {
		log.Fatalf("Invalid Auth Service URL: %v", err)
	}
	proxyLogin := httputil.NewSingleHostReverseProxy(targetLogin)

	targetTask, err := url.Parse(taskURLStr)
	if err != nil {
		log.Fatalf("Invalid Task Service URL: %v", err)
	}
	proxyTask := httputil.NewSingleHostReverseProxy(targetTask)

	//  Define the Reverse Proxy Routing Routes
	http.HandleFunc("/login", rateLimiter(func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetLogin.Host
		proxyLogin.ServeHTTP(w, r)
	}, 10, time.Minute))

	http.HandleFunc("/register", rateLimiter(func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetLogin.Host
		proxyLogin.ServeHTTP(w, r)
	}, 10, time.Minute))

	http.HandleFunc("/logout", rateLimiter(func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetLogin.Host
		proxyLogin.ServeHTTP(w, r)
	}, 10, time.Minute))

	http.HandleFunc("/refresh", rateLimiter(func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetLogin.Host
		proxyLogin.ServeHTTP(w, r)
	}, 10, time.Minute))

	http.HandleFunc("/tasks", rateLimiter(func(w http.ResponseWriter, r *http.Request) {
		r.Host = targetTask.Host
		proxyTask.ServeHTTP(w, r)
	}, 20, time.Minute))

	fmt.Println("Gateway listening on port 8000...")
	log.Fatal(http.ListenAndServe(":8000", nil))
}