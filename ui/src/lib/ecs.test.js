import { describe, expect, test } from "bun:test";
import { countECSResources, countRunningECSTasks, isActiveTask } from "./ecs";

describe("ECS count helpers", () => {
  test("counts six running service replicas and standalone tasks without counting pending or stopped tasks", () => {
    const tasks = [
      ["RUNNING", "service:api"],
      ["RUNNING", "service:api"],
      ["RUNNING", "service:frontend"],
      ["RUNNING", "service:worker"],
      ["RUNNING", "service:gateway"],
      ["RUNNING", "family:job"],
      ["PENDING", "service:worker"],
      ["STOPPED", "family:job"],
    ].map(([lastStatus, group], index) => ({
      arn: `arn:task/${index}`,
      clusterArn: "arn:cluster/app",
      taskDefinitionArn: "arn:td/app:1",
      lastStatus,
      desiredStatus: lastStatus === "STOPPED" ? "STOPPED" : "RUNNING",
      group,
    }));

    expect(countRunningECSTasks({ tasks })).toBe(6);
    expect(countRunningECSTasks({})).toBe(0);
    expect(countRunningECSTasks(undefined)).toBe(0);
  });

  test("treats non-stopped tasks as active", () => {
    expect(
      isActiveTask({
        arn: "t1",
        clusterArn: "c1",
        taskDefinitionArn: "d1",
        lastStatus: "RUNNING",
        desiredStatus: "RUNNING",
      }),
    ).toBe(true);
    expect(
      isActiveTask({
        arn: "t2",
        clusterArn: "c1",
        taskDefinitionArn: "d1",
        lastStatus: "PENDING",
        desiredStatus: "RUNNING",
      }),
    ).toBe(true);
    expect(
      isActiveTask({
        arn: "t3",
        clusterArn: "c1",
        taskDefinitionArn: "d1",
        lastStatus: "PROVISIONING",
        desiredStatus: "RUNNING",
      }),
    ).toBe(true);
    expect(
      isActiveTask({
        arn: "t4",
        clusterArn: "c1",
        taskDefinitionArn: "d1",
        lastStatus: "STOPPED",
        desiredStatus: "STOPPED",
      }),
    ).toBe(false);
    expect(
      isActiveTask({
        arn: "t5",
        clusterArn: "c1",
        taskDefinitionArn: "d1",
        lastStatus: " stopped ",
        desiredStatus: "STOPPED",
      }),
    ).toBe(false);
  });

  test("excludes stopped tasks retained after container restarts", () => {
    const base = {
      clusters: [
        {
          name: "default",
          arn: "arn:cluster/default",
          status: "ACTIVE",
          runningTasks: 1,
          pendingTasks: 0,
          activeServices: 1,
        },
      ],
      services: [
        {
          name: "api",
          arn: "arn:service/api",
          clusterArn: "arn:cluster/default",
          taskDefinitionArn: "arn:td/api:1",
          desiredCount: 1,
          runningCount: 1,
          pendingCount: 0,
          status: "ACTIVE",
        },
      ],
      taskDefinitions: [],
    };

    expect(
      countECSResources({
        ...base,
        tasks: [
          {
            arn: "arn:task/running-1",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/api:1",
            group: "service:api",
            lastStatus: "RUNNING",
            desiredStatus: "RUNNING",
          },
        ],
      }),
    ).toBe(3);

    expect(
      countECSResources({
        ...base,
        tasks: [
          {
            arn: "arn:task/stopped-1",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/api:1",
            group: "service:api",
            lastStatus: "STOPPED",
            desiredStatus: "STOPPED",
          },
          {
            arn: "arn:task/stopped-2",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/api:1",
            group: "service:api",
            lastStatus: "STOPPED",
            desiredStatus: "STOPPED",
          },
          {
            arn: "arn:task/stopped-3",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/api:1",
            group: "service:api",
            lastStatus: "STOPPED",
            desiredStatus: "STOPPED",
          },
          {
            arn: "arn:task/running-4",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/api:1",
            group: "service:api",
            lastStatus: "RUNNING",
            desiredStatus: "RUNNING",
          },
        ],
      }),
    ).toBe(3);
  });

  test("does not count the implicit empty default cluster", () => {
    const defaultCluster = {
      name: "default",
      arn: "arn:cluster/default",
      status: "ACTIVE",
      runningTasks: 0,
      pendingTasks: 0,
      activeServices: 0,
    };
    expect(
      countECSResources({ clusters: [defaultCluster], services: [], tasks: [], taskDefinitions: [] }),
    ).toBe(0);

    // Only stopped tasks left behind: still empty.
    expect(
      countECSResources({
        clusters: [defaultCluster],
        services: [],
        tasks: [
          {
            arn: "arn:task/stopped",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/job:1",
            lastStatus: "STOPPED",
            desiredStatus: "STOPPED",
          },
        ],
        taskDefinitions: [],
      }),
    ).toBe(0);

    // A standalone running task makes the default cluster count.
    expect(
      countECSResources({
        clusters: [{ ...defaultCluster, runningTasks: 1 }],
        services: [],
        tasks: [
          {
            arn: "arn:task/running",
            clusterArn: "arn:cluster/default",
            taskDefinitionArn: "arn:td/job:1",
            lastStatus: "RUNNING",
            desiredStatus: "RUNNING",
          },
        ],
        taskDefinitions: [],
      }),
    ).toBe(2);

    // Empty user-created clusters still count.
    expect(
      countECSResources({
        clusters: [defaultCluster, { ...defaultCluster, name: "app", arn: "arn:cluster/app" }],
        services: [],
        tasks: [],
        taskDefinitions: [],
      }),
    ).toBe(1);
  });

  test("handles empty or missing ECS overview", () => {
    expect(countECSResources(undefined)).toBe(0);
    expect(countECSResources(null)).toBe(0);
    expect(countECSResources({ clusters: [], services: [], tasks: [], taskDefinitions: [] })).toBe(
      0,
    );
  });
});
