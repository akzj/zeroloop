package center

import (
	"net/http"
	"net/url"

	"github.com/akzj/zeroloop/internal/center/centeralert"
	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/gin-gonic/gin"
)

func newWebRouter(c config, web *centeroidc.Web, store *storeclient.Client, workers *centerworker.Hub, broker *agentStateBroker, alerts *centeralert.Log, spa http.Handler) *gin.Engine {
	router := newRouter()
	router.NoRoute(serveHTTP(spa))

	router.Any("/auth/*path", gin.WrapH(web.Routes()))
	router.Any("/auth", func(c *gin.Context) {
		target := *c.Request.URL
		target.Path, target.RawPath = "/auth/", ""
		http.Redirect(c.Writer, c.Request, target.RequestURI(), http.StatusMovedPermanently)
	})

	api := router.Group("/v1")
	getHTTP(api, "/session", sessionHandler(web))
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
	agents.POST("", serveHTTP(chatCreateAgent(web, store)))
	getHTTP(agents, "/:agent/messages", chatListMessages(web, store))
	agents.POST("/:agent/messages", serveHTTP(chatPostMessage(web, store)))
	getHTTP(agents, "/:agent/tool-calls", chatListToolCalls(web, store))
	getHTTP(agents, "/:agent/executor-access", agentExecutorAccessHandler(web, store))
	agents.PATCH("/:agent/executor-access", serveHTTP(changeAgentExecutorAccessHandler(web, store, c.WebOrigin)))
	getHTTP(agents, "/:agent/jobs/:id", webJobDetailsHandler(web, store, c.ViewerOrigin))

	admin := api.Group("/admin", requireAdmin(web, c.isAdmin))
	getHTTP(admin, "/enrollment", http.RedirectHandler(c.EnrollmentAdmin, http.StatusSeeOther))
	getHTTP(admin, "/policy", adminExecutionPolicy(web, store))
	admin.POST("/policy/grant", serveHTTP(adminPolicyChange(web, c.WebOrigin, store.ChangePolicyGrant)))
	admin.POST("/policy/delegation", serveHTTP(adminPolicyChange(web, c.WebOrigin, store.ChangePolicyDelegation)))
	admin.POST("/workspace-handoff", serveHTTP(adminWorkspaceHandoff(c.WebOrigin, store)))
	getHTTP(admin, "/alerts", adminAlertsHandler(web, alerts))
	return router
}

func newWorkerRouter(identity *centeridentity.Authenticator, issuer *edgeauth.InternalClient, store *storeclient.Client, scheduler centerschedule.Scheduler, workers *centerworker.Hub, broker *agentStateBroker) *gin.Engine {
	router := newRouter()
	router.GET(centerprotocol.WorkerPath, serveHTTP(workers))
	api := router.Group("/v1")
	api.POST("/agent-state", serveHTTP(receiveAgentState(identity, store, broker)))
	api.POST("/jobs", serveHTTP(jobSubmitHandler(identity, scheduler, store, store, store.ResolveAgentScope)))
	tools := api.Group("/agent-tools")
	tools.POST("/history", serveHTTP(recordToolCallHandler(identity, store)))
	tools.POST("/:action", serveHTTP(agentToolsHandler(identity, store)))
	getHTTP(router, edgeauth.StatusPath+":subject/:purpose", edgeHandler(identity, issuer))
	return router
}

func newExecutorRouter(identity *centeridentity.Authenticator, issuer *edgeauth.InternalClient, store *storeclient.Client, executor http.Handler) *gin.Engine {
	router := newRouter()
	router.GET(centerprotocol.ExecutorPath, serveHTTP(executor))
	jobs := router.Group("/v1/jobs/:id")
	mountExecutorJobs(jobs, identity, store, store, store)
	jobs.POST("/:action", serveHTTP(executorJobToolHandler(identity, store)))
	getHTTP(router, "/v1/workers/:id/sign-pub", executorSignPubHandler(identity, store))

	edge := edgeHandler(identity, issuer)
	getHTTP(router, edgeauth.StatusPath+":subject/:purpose", edge)
	for _, path := range []string{edgeauth.ChallengePath, edgeauth.BindPath, edgeauth.SubmitPath, edgeauth.CollectPath} {
		router.POST(path, serveHTTP(edge))
	}
	return router
}

func mountExecutorJobs(jobs *gin.RouterGroup, identity *centeridentity.Authenticator, store storeprotocol.Dispatch, envelopes envelopeStore, sealed sealedStore) {
	getHTTP(jobs, "/signed", jobSignedHandler(identity, store, envelopes))
	getHTTP(jobs, "/sealed", jobSealedHandler(identity, store, sealed))
	jobs.PUT("/logs", serveHTTP(jobLogsHandler(identity, store, sealed)))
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
