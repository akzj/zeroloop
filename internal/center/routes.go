package center

import (
	"net/http"
	"net/url"

	"github.com/akzj/zeroloop/internal/storeprotocol"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/gin-gonic/gin"
)

func newWebRouter(c config, web *centeroidc.Web, store *storeclient.Client, events *eventHub, workers *centerworker.Hub, broker *agentStateBroker, alerts *centeralert.Log, spa http.Handler) *gin.Engine {
	router := newRouter()
	router.NoRoute(serveHTTP(spa))
	getHTTP(router, "/livez", health(nil))
	getHTTP(router, "/readyz", health(store.Ready))

	router.Any("/auth/*path", gin.WrapH(web.Routes()))
	router.Any("/auth", func(c *gin.Context) {
		target := *c.Request.URL
		target.Path, target.RawPath = "/auth/", ""
		http.Redirect(c.Writer, c.Request, target.RequestURI(), http.StatusMovedPermanently)
	})

	api := router.Group("/v1")
	profiles := c.profiles.web(web, store, c.WebOrigin)
	getHTTP(api, "/llm-profiles", profiles)
	api.PUT("/llm-profiles", serveHTTP(profiles))
	api.DELETE("/llm-profiles/:profile", serveHTTP(profiles))
	getHTTP(api, "/session", sessionHandler(web, c.isAdmin))
	getHTTP(api, "/agent-state", streamAgentState(web, broker))

	jobs := api.Group("/jobs")
	getHTTP(jobs, "", jobsListHandler(web, store))
	getHTTP(jobs, "/:id", jobsGetHandler(web, store))

	workspaces := api.Group("/workspaces")
	getHTTP(workspaces, "", chatListWorkspaces(web, store))
	workspaces.POST("", serveHTTP(chatCreateWorkspace(web, store)))
	getHTTP(workspaces, "/:ws/context-usage", workspaceContextHandler(web, store, workers))

	agents := workspaces.Group("/:ws/agents")
	getHTTP(agents, "", chatListAgents(web, store))
	getHTTP(api, "/archived-agents", archiveList(web, store))
	api.POST("/agents/archive", serveHTTP(archiveCommand(web, store, broker, c.WebOrigin, true, true)))
	for _, action := range []string{"archive", "unarchive"} {
		agents.POST("/:agent/"+action, serveHTTP(archiveCommand(web, store, broker, c.WebOrigin, action == "archive", false)))
	}
	agents.PATCH("/:agent", serveHTTP(c.profiles.editAgent(web, store, broker, c.WebOrigin)))
	agents.POST("", serveHTTP(chatCreateAgent(web, store, c.profiles)))
	getHTTP(workspaces, "/:ws/agent-states", agentControl(web, store, workers, c.WebOrigin, "status", true))
	for _, path := range []string{"/usage", "/workspaces/:ws/usage", "/workspaces/:ws/agents/:agent/usage"} {
		getHTTP(api, path, usageHandler(web, store))
	}
	for _, path := range []string{"/workspaces/:ws/budget", "/workspaces/:ws/agents/:agent/budget"} {
		h := budgetHandler(web, store, c.WebOrigin)
		getHTTP(api, path, h)
		api.PUT(path, serveHTTP(h))
	}
	getHTTP(agents, "/:agent/status", agentControl(web, store, workers, c.WebOrigin, "status", false))
	for _, action := range []string{"stop", "resume"} {
		agents.POST("/:agent/"+action, serveHTTP(agentControl(web, store, workers, c.WebOrigin, action, false)))
	}
	agents.POST("/:agent/compact", serveHTTP(compactAgentHandler(web, store, workers, c.WebOrigin)))
	getHTTP(agents, "/:agent/messages", chatListMessages(web, store))
	agents.GET("/:agent/events", serveHTTP(chatEvents(web, events)))
	agents.GET("/:agent/reply-stream", serveHTTP(events.previews.stream(web, store)))
	getHTTP(agents, "/:agent/image-config", imageUpload(web, store, c.WebOrigin, c.ViewerOrigin, true))
	agents.POST("/:agent/messages", serveHTTP(imageUpload(web, store, c.WebOrigin, c.ViewerOrigin, false)))
	getHTTP(agents, "/:agent/tool-calls", chatListToolCalls(web, store))
	getHTTP(agents, "/:agent/executor-access", agentExecutorAccessHandler(web, store))
	agents.PATCH("/:agent/executor-access", serveHTTP(changeAgentExecutorAccessHandler(web, store, c.WebOrigin)))
	getHTTP(agents, "/:agent/jobs", ownerJobs(web, store, c.WebOrigin))
	agents.POST("/:agent/jobs/:id/cancel", serveHTTP(ownerJobs(web, store, c.WebOrigin)))
	agents.POST("/:agent/stop-and-cancel", serveHTTP(agentControl(web, store, workers, c.WebOrigin, "stop-and-cancel", false)))
	getHTTP(agents, "/:agent/jobs/:id", webJobDetailsHandler(web, store, c.ViewerOrigin))

	admin := api.Group("/admin", requireAdmin(web, c.isAdmin))
	getHTTP(admin, "/access-directory", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := chatSessionUser(web, w, r); !ok {
			return
		}
		page, err := store.AccessDirectory(r.Context(), storeprotocol.LookupRequest{Key: r.URL.Query().Get("after")})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		chatWriteJSON(w, page)
	}))
	getHTTP(admin, "/executors", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := chatSessionUser(web, w, r); !ok {
			return
		}
		page, err := store.ExecutorDirectory(r.Context(), storeprotocol.LookupRequest{Key: r.URL.Query().Get("after")})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		chatWriteJSON(w, page)
	}))
	getHTTP(admin, "/enrollment", enrollmentAdmin(c, web, "/"))
	for _, path := range []string{"/join/create", "/join/approve", "/invite", "/revoke", "/output-key"} {
		admin.POST("/enrollment"+path, serveHTTP(enrollmentAdmin(c, web, path)))
	}
	getHTTP(admin, "/policy", adminExecutionPolicy(web, store))
	admin.POST("/policy/grant", serveHTTP(adminPolicyChange(web, c.WebOrigin, store.ChangePolicyGrant)))
	admin.POST("/policy/executor-profile", serveHTTP(adminPolicyChange(web, c.WebOrigin, store.ChangeExecutorProfile)))
	admin.POST("/policy/delegation", serveHTTP(adminPolicyChange(web, c.WebOrigin, store.ChangePolicyDelegation)))
	admin.POST("/workspace-handoff", serveHTTP(adminWorkspaceHandoff(c.WebOrigin, store)))
	getHTTP(admin, "/status", runtimeStatus(store, events, c.CenterID))
	getHTTP(admin, "/alerts", adminAlertsHandler(web, alerts))
	return router
}

func newWorkerRouter(identity *centeridentity.Authenticator, issuer *edgeauth.InternalClient, store *storeclient.Client, scheduler centerschedule.Scheduler, workers *centerworker.Hub, hub *eventHub, profiles *profileVault, broker *agentStateBroker) *gin.Engine {
	router := newRouter()
	router.GET(centerprotocol.WorkerPath, serveHTTP(workers))
	api := router.Group("/v1")
	api.POST("/llm-binding", serveHTTP(profiles.worker(identity, store)))
	api.POST("/budget", serveHTTP(workerBudget(identity, store)))
	api.POST("/usage", serveHTTP(workerUsage(identity, store)))
	api.POST("/image-read", serveHTTP(imageRead(identity, store)))
	api.POST("/agent-failure", serveHTTP(receiveAgentFailure(identity, store)))
	api.POST("/jobs", serveHTTP(timedToolHandler(jobSubmitHandler(identity, scheduler, store, store, store.ResolveAgentScope))))
	tools := api.Group("/agent-tools")
	tools.POST("/history", serveHTTP(timedToolHandler(recordToolCallHandler(identity, store))))
	tools.POST("/:action", serveHTTP(timedToolHandler(agentToolsHandler(identity, store, hub, broker, workers))))
	getHTTP(router, edgeauth.StatusPath+":subject/:purpose", edgeHandler(identity, issuer))
	return router
}

func newExecutorRouter(identity *centeridentity.Authenticator, issuer *edgeauth.InternalClient, store *storeclient.Client, executor http.Handler) *gin.Engine {
	router := newRouter()
	router.GET(centerprotocol.ExecutorPath, serveHTTP(executor))
	jobs := router.Group("/v1/jobs/:id")
	jobs.PUT("/logs", serveHTTP(timedToolHandler(uploadFinalLogsHandler(identity, store, store))))
	jobs.POST("/output", serveHTTP(publishOutputSnapshotHandler(identity, store)))
	getHTTP(router, "/v1/workers/:id/sign-pub", executorSignPubHandler(identity, store))

	edge := edgeHandler(identity, issuer)
	getHTTP(router, edgeauth.StatusPath+":subject/:purpose", edge)
	for _, path := range []string{edgeauth.ChallengePath, edgeauth.BindPath, edgeauth.SubmitPath, edgeauth.CollectPath} {
		router.POST(path, serveHTTP(edge))
	}
	return router
}

func newRouter() *gin.Engine {
	router := gin.New()
	router.RedirectTrailingSlash = false
	router.UseEscapedPath = true
	router.UnescapePathValues = false
	router.NoRoute(serveHTTP(http.HandlerFunc(http.NotFound)))
	return router
}

// getHTTP retains the net/http convention that GET routes also handle HEAD.
func getHTTP(routes gin.IRoutes, path string, handler http.Handler) {
	wrapped := serveHTTP(handler)
	routes.GET(path, wrapped)
	routes.HEAD(path, wrapped)
}

// serveHTTP carries Gin's route parameters into the standard request used by
// existing handlers. Decode segments individually so '+' remains literal.
func serveHTTP(handler http.Handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		for _, param := range c.Params {
			value, err := url.PathUnescape(param.Value)
			if err != nil {
				http.Error(c.Writer, "invalid path parameter", http.StatusBadRequest)
				return
			}
			c.Request.SetPathValue(param.Key, value)
		}
		handler.ServeHTTP(c.Writer, c.Request)
	}
}
